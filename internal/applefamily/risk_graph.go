package applefamily

import (
	"context"
	"encoding/base64"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
)

// Each entry is also its own flight. Invalidating detaches even an unfinished
// read, so it can finish for its waiters without repopulating the cache.
type antiBanReadCache[T any] struct {
	mu    sync.Mutex
	entry *antiBanRead[T]
}

type antiBanRead[T any] struct {
	done      chan struct{}
	hasCipher bool
	cachedAt  time.Time
	expires   time.Time
	value     T
	err       error
}

func (c *antiBanReadCache[T]) invalidate() {
	c.mu.Lock()
	c.entry = nil
	c.mu.Unlock()
}

func (c *antiBanReadCache[T]) get(ctx context.Context, s *Service, load func(context.Context) (T, bool, error), clone func(T) T) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	now := s.clock()
	hasCipher := s.cipher != nil
	c.mu.Lock()
	e := c.entry
	stale := e == nil || e.hasCipher != hasCipher ||
		(!e.expires.IsZero() && (now.Before(e.cachedAt) || !now.Before(e.expires))) ||
		(e.expires.IsZero() && now.Before(e.cachedAt))
	if stale {
		e = &antiBanRead[T]{done: make(chan struct{}), hasCipher: hasCipher, cachedAt: now}
		c.entry = e
		go func() {
			runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			val, cacheable, err := load(runCtx)
			if err == nil {
				err = runCtx.Err()
			}
			completedAt := s.clock()
			c.mu.Lock()
			e.value = val
			e.err = err
			e.cachedAt = completedAt
			e.expires = completedAt.Add(15 * time.Second)
			if (e.err != nil || !cacheable) && c.entry == e {
				c.entry = nil
			}
			close(e.done)
			c.mu.Unlock()
		}()
	}
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return zero, ctx.Err()
	case <-e.done:
		if e.err != nil {
			return e.value, e.err
		}
		if clone != nil {
			return clone(e.value), nil
		}
		return e.value, nil
	}
}

func cloneTimePtr(src *time.Time) *time.Time {
	if src == nil {
		return nil
	}
	cp := *src
	return &cp
}

func cloneAntiBanRiskGraph(src domain.AntiBanRiskGraph) domain.AntiBanRiskGraph {
	out := src
	if src.EgressClusters != nil {
		out.EgressClusters = make([]domain.EgressClusterRisk, len(src.EgressClusters))
		for i, c := range src.EgressClusters {
			c.AccountIDs = slices.Clone(c.AccountIDs)
			c.AccountEmails = slices.Clone(c.AccountEmails)
			out.EgressClusters[i] = c
		}
	}
	if src.SubnetClusters != nil {
		out.SubnetClusters = make([]domain.EgressClusterRisk, len(src.SubnetClusters))
		for i, c := range src.SubnetClusters {
			c.AccountIDs = slices.Clone(c.AccountIDs)
			c.AccountEmails = slices.Clone(c.AccountEmails)
			out.SubnetClusters[i] = c
		}
	}
	out.GeoMismatches = slices.Clone(src.GeoMismatches)
	out.ReprovisionAlerts = slices.Clone(src.ReprovisionAlerts)
	if src.FamilyContagion != nil {
		out.FamilyContagion = make([]domain.FamilyContagionRisk, len(src.FamilyContagion))
		for i, f := range src.FamilyContagion {
			f.FrozenMemberIDs = slices.Clone(f.FrozenMemberIDs)
			f.FrozenMemberEmails = slices.Clone(f.FrozenMemberEmails)
			f.ObservingAccountIDs = slices.Clone(f.ObservingAccountIDs)
			f.ObserveUntil = cloneTimePtr(f.ObserveUntil)
			out.FamilyContagion[i] = f
		}
	}
	if src.HardwareClusters != nil {
		out.HardwareClusters = make([]domain.HardwareClusterRisk, len(src.HardwareClusters))
		for i, h := range src.HardwareClusters {
			h.AccountIDs = slices.Clone(h.AccountIDs)
			h.AccountEmails = slices.Clone(h.AccountEmails)
			out.HardwareClusters[i] = h
		}
	}
	out.VelocityAlerts = slices.Clone(src.VelocityAlerts)
	if src.TrustedPhoneClusters != nil {
		out.TrustedPhoneClusters = make([]domain.TrustedPhoneCluster, len(src.TrustedPhoneClusters))
		for i, p := range src.TrustedPhoneClusters {
			p.AccountIDs = slices.Clone(p.AccountIDs)
			p.AccountEmails = slices.Clone(p.AccountEmails)
			p.Sources = slices.Clone(p.Sources)
			out.TrustedPhoneClusters[i] = p
		}
	}
	return out
}

func cloneAccountRiskStates(src []domain.AccountRiskState) []domain.AccountRiskState {
	if src == nil {
		return nil
	}
	out := make([]domain.AccountRiskState, len(src))
	for i, st := range src {
		st.FrozenUntil = cloneTimePtr(st.FrozenUntil)
		out[i] = st
	}
	return out
}

func cloneFrozenLabels(src map[int64]frozenAccountLabel) map[int64]frozenAccountLabel {
	if src == nil {
		return nil
	}
	out := make(map[int64]frozenAccountLabel, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func cloneAntiBanGraphSnapshot(src antiBanGraphSnapshot) antiBanGraphSnapshot {
	return antiBanGraphSnapshot{
		graph:  cloneAntiBanRiskGraph(src.graph),
		labels: cloneFrozenLabels(src.labels),
		frozen: cloneAccountRiskStates(src.frozen),
	}
}

func cloneAntiBanOverview(src AntiBanOverview) AntiBanOverview {
	out := src
	out.frozenLabels = cloneFrozenLabels(src.frozenLabels)
	if src.ActiveBreakers != nil {
		out.ActiveBreakers = make([]EgressSnapshot, len(src.ActiveBreakers))
		for i, b := range src.ActiveBreakers {
			b.TrippedAt = cloneTimePtr(b.TrippedAt)
			b.OpenUntil = cloneTimePtr(b.OpenUntil)
			out.ActiveBreakers[i] = b
		}
	}
	out.FrozenAccounts = cloneAccountRiskStates(src.FrozenAccounts)
	if src.Protections != nil {
		out.Protections = make(map[string]bool, len(src.Protections))
		for k, v := range src.Protections {
			out.Protections[k] = v
		}
	}
	out.RiskGraph = cloneAntiBanRiskGraph(src.RiskGraph)
	return out
}

func (s *Service) invalidateAntiBanReads() {
	s.antiBan.graphCache.invalidate()
	s.antiBan.overviewCache.invalidate()
}

type frozenAccountLabel struct{ Email, Name string }

type antiBanGraphSnapshot struct {
	graph  domain.AntiBanRiskGraph
	labels map[int64]frozenAccountLabel
	frozen []domain.AccountRiskState
}

type riskGraphAccountListRepository interface {
	ListAccounts(ctx context.Context) ([]domain.Account, error)
}

type riskGraphFamilyOverviewRepository interface {
	ListFamilyOverview(ctx context.Context, query, role string, limit, offset int) ([]store.FamilyOverviewRow, int, error)
}

type riskGraphNativeDeviceRepository interface {
	ListNativeDeviceCiphertexts(ctx context.Context) ([]domain.NativeDevice, error)
}

type riskGraphVelocityRepository interface {
	ListSensitiveVelocityCounts(ctx context.Context, since time.Time) ([]store.SensitiveVelocityCount, error)
}

type riskGraphTrustedPhoneRepository interface {
	ListLatestTrustedPhoneSnapshots(ctx context.Context) ([]domain.TrustedPhoneSnapshot, error)
}

// AntiBanRiskGraph 批量无 N+1 聚合账号出口聚类、/24 网段密度、GeoIP 错配、
// 设备重建告警、家庭组连坐半径、24h 高敏操作频控与预热阶段分布。
func (s *Service) AntiBanRiskGraph(ctx context.Context) (domain.AntiBanRiskGraph, error) {
	snapshot, err := s.antiBanGraphSnapshot(ctx)
	return snapshot.graph, err
}

func (s *Service) antiBanGraphSnapshot(ctx context.Context) (antiBanGraphSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil {
		snapshot, _, err := s.loadAntiBanGraph(ctx)
		return snapshot, err
	}
	return s.antiBan.graphCache.get(ctx, s, s.loadAntiBanGraph, cloneAntiBanGraphSnapshot)
}

func (s *Service) loadAntiBanGraph(ctx context.Context) (antiBanGraphSnapshot, bool, error) {
	snapshot := antiBanGraphSnapshot{labels: make(map[int64]frozenAccountLabel)}
	graph, err := s.buildAntiBanRiskGraph(ctx, &snapshot)
	snapshot.graph = graph
	return snapshot, err == nil, err
}

func (s *Service) buildAntiBanRiskGraph(ctx context.Context, snapshot *antiBanGraphSnapshot) (domain.AntiBanRiskGraph, error) {
	now := s.clock()
	graph := domain.AntiBanRiskGraph{
		GeneratedAt:          now,
		EgressClusters:       []domain.EgressClusterRisk{},
		SubnetClusters:       []domain.EgressClusterRisk{},
		GeoMismatches:        []domain.GeoMismatchRisk{},
		ReprovisionAlerts:    []domain.ReprovisionAlert{},
		FamilyContagion:      []domain.FamilyContagionRisk{},
		HardwareClusters:     []domain.HardwareClusterRisk{},
		VelocityAlerts:       []domain.SensitiveVelocityAlert{},
		TrustedPhoneClusters: []domain.TrustedPhoneCluster{},
	}
	if s == nil || s.repo == nil {
		return graph, nil
	}
	policy := s.AntiBanPolicy(ctx)
	velocityRepo, hasVelocityCounts := s.repo.(riskGraphVelocityRepository)

	var (
		accounts        []domain.Account
		profiles        []domain.ProxyEgressProfile
		frozenStates    []domain.AccountRiskState
		events7d        []domain.AccountAntiBanEvent
		trustedSinceMap map[int64]time.Time
		exemptions      map[int64]domain.AccountWarmupExemption
		familyRows      []store.FamilyOverviewRow
		phoneSnapshots  []domain.TrustedPhoneSnapshot
	)

	hasAccountsRepo := false
	if repo, ok := s.repo.(riskGraphAccountListRepository); ok {
		hasAccountsRepo = true
		list, err := repo.ListAccounts(ctx)
		if err != nil {
			return graph, err
		}
		accounts = list
	}
	if repo, ok := s.repo.(proxyEgressProfileRepository); ok {
		list, err := repo.ListAccountProxyEgressProfiles(ctx)
		if err != nil {
			return graph, err
		}
		profiles = list
	}
	if repo, ok := s.repo.(antiBanRepository); ok {
		list, err := repo.ListFrozenAccountRiskStates(ctx, now)
		if err != nil {
			return graph, err
		}
		frozenStates = list
		snapshot.frozen = list
	}
	if repo, ok := s.repo.(antiBanEventRepository); ok {
		kind := ""
		if hasVelocityCounts {
			kind = domain.AntiBanEventKindReprovision
		}
		list, err := repo.ListAccountAntiBanEventsSince(ctx, kind, now.Add(-7*24*time.Hour))
		if err != nil {
			return graph, err
		}
		events7d = list
	}
	if repo, ok := s.repo.(accountTrustedSinceRepository); ok {
		m, err := repo.ListAccountTrustedSinceMap(ctx)
		if err != nil {
			return graph, err
		}
		trustedSinceMap = m
	}
	if repo, ok := s.repo.(accountWarmupExemptionRepository); ok {
		m, err := repo.ListAccountWarmupExemptions(ctx)
		if err != nil {
			return graph, err
		}
		exemptions = m
	}
	if repo, ok := s.repo.(riskGraphTrustedPhoneRepository); ok {
		list, err := repo.ListLatestTrustedPhoneSnapshots(ctx)
		if err != nil {
			return graph, err
		}
		phoneSnapshots = list
	}
	// 仅在实现 ListAccounts（真实 store 或完整图谱 repo）时调用 ListFamilyOverview，避免精简 stub panic。
	if hasAccountsRepo {
		if repo, ok := s.repo.(riskGraphFamilyOverviewRepository); ok {
			const pageSize = 500
			const maxPages = 200
			for page := 0; page < maxPages; page++ {
				rows, total, err := repo.ListFamilyOverview(ctx, "", "", pageSize, page*pageSize)
				if err != nil {
					slog.WarnContext(ctx, "antiban_risk_graph_family_overview_failed", slog.String("error", err.Error()))
					break
				}
				familyRows = append(familyRows, rows...)
				if len(rows) == 0 || len(familyRows) >= total || len(rows) < pageSize {
					break
				}
			}
		}
	}

	accountByID := make(map[int64]domain.Account, len(accounts))
	for _, acc := range accounts {
		accountByID[acc.ID] = acc
	}
	profileByAccount := make(map[int64]domain.ProxyEgressProfile, len(profiles))
	validProfiles := make([]domain.ProxyEgressProfile, 0, len(profiles))
	for _, p := range profiles {
		if acc, ok := accountByID[p.AccountID]; ok {
			if !s.isProxyEgressProfileCurrent(acc, p) {
				continue
			}
		}
		profileByAccount[p.AccountID] = p
		validProfiles = append(validProfiles, p)
	}
	frozenByAccount := make(map[int64]domain.AccountRiskState, len(frozenStates))
	for _, st := range frozenStates {
		if st.IsFrozen(now) {
			frozenByAccount[st.AccountID] = st
			if acc, ok := accountByID[st.AccountID]; ok {
				snapshot.labels[st.AccountID] = frozenAccountLabel{Email: acc.Email, Name: acc.Name}
			}
		}
	}

	emailFor := func(accountID int64) string {
		if acc, ok := accountByID[accountID]; ok {
			if strings.TrimSpace(acc.Email) != "" {
				return acc.Email
			}
			return acc.Name
		}
		return ""
	}
	type phoneClusterBucket struct {
		cluster  domain.TrustedPhoneCluster
		accounts map[int64]string
		sources  map[string]struct{}
	}
	phoneBuckets := make(map[string]*phoneClusterBucket)
	for _, snapshot := range phoneSnapshots {
		if acc, ok := accountByID[snapshot.AccountID]; ok {
			currentLogin := strings.TrimSpace(acc.LoginID())
			snapIdentity := strings.TrimSpace(snapshot.AccountIdentity)
			if currentLogin != "" && snapIdentity != "" && !strings.EqualFold(currentLogin, snapIdentity) {
				continue
			}
		}
		for _, phone := range snapshot.Phones {
			fingerprint := strings.TrimSpace(phone.Fingerprint)
			if fingerprint == "" {
				continue
			}
			bucket := phoneBuckets[fingerprint]
			if bucket == nil {
				bucket = &phoneClusterBucket{
					cluster: domain.TrustedPhoneCluster{
						Fingerprint: fingerprint, DialCode: phone.DialCode, LastDigits: phone.LastDigits,
						MaskedSample: phone.MaskedSample, Severity: domain.RiskSeverityWarn, IsCandidate: true,
					},
					accounts: make(map[int64]string), sources: make(map[string]struct{}),
				}
				phoneBuckets[fingerprint] = bucket
			}
			email := emailFor(snapshot.AccountID)
			if email == "" {
				email = snapshot.AccountIdentity
			}
			bucket.accounts[snapshot.AccountID] = email
			if source := strings.TrimSpace(snapshot.Source); source != "" {
				bucket.sources[source] = struct{}{}
			}
			if snapshot.ObservedAt.After(bucket.cluster.LastSeenAt) {
				bucket.cluster.LastSeenAt = snapshot.ObservedAt
				bucket.cluster.MaskedSample = phone.MaskedSample
				bucket.cluster.DialCode = phone.DialCode
				bucket.cluster.LastDigits = phone.LastDigits
			}
		}
	}
	for _, bucket := range phoneBuckets {
		if len(bucket.accounts) < 2 {
			continue
		}
		bucket.cluster.AccountIDs = make([]int64, 0, len(bucket.accounts))
		for id := range bucket.accounts {
			bucket.cluster.AccountIDs = append(bucket.cluster.AccountIDs, id)
		}
		slices.Sort(bucket.cluster.AccountIDs)
		bucket.cluster.AccountEmails = make([]string, 0, len(bucket.cluster.AccountIDs))
		for _, id := range bucket.cluster.AccountIDs {
			bucket.cluster.AccountEmails = append(bucket.cluster.AccountEmails, bucket.accounts[id])
		}
		for source := range bucket.sources {
			bucket.cluster.Sources = append(bucket.cluster.Sources, source)
		}
		slices.Sort(bucket.cluster.Sources)
		graph.TrustedPhoneClusters = append(graph.TrustedPhoneClusters, bucket.cluster)
	}
	sort.Slice(graph.TrustedPhoneClusters, func(i, j int) bool {
		a, b := graph.TrustedPhoneClusters[i], graph.TrustedPhoneClusters[j]
		if len(a.AccountIDs) != len(b.AccountIDs) {
			return len(a.AccountIDs) > len(b.AccountIDs)
		}
		return a.Fingerprint < b.Fingerprint
	})
	if err := s.restoreFamilyRiskObservations(ctx); err != nil {
		return graph, err
	}
	if s.cipher != nil && hasAccountsRepo {
		if repo, ok := s.repo.(riskGraphNativeDeviceRepository); ok {
			devices, err := repo.ListNativeDeviceCiphertexts(ctx)
			if err != nil {
				return graph, err
			}
			graph.HardwareClusters = s.hardwareClusters(devices, accountByID, emailFor)
		}
	}

	// 1. 出口聚类 & 2. /24 网段聚类
	type clusterAcc struct {
		risk domain.EgressClusterRisk
		seen map[int64]struct{}
	}
	egressBuckets := make(map[string]*clusterAcc)
	subnetBuckets := make(map[string]*clusterAcc)

	addToBucket := func(buckets map[string]*clusterAcc, key string, acc domain.Account, prof *domain.ProxyEgressProfile, isDirect bool) {
		b := buckets[key]
		if b == nil {
			b = &clusterAcc{
				risk: domain.EgressClusterRisk{
					EgressKey:     key,
					IsDirect:      isDirect,
					AccountIDs:    []int64{},
					AccountEmails: []string{},
				},
				seen: make(map[int64]struct{}),
			}
			buckets[key] = b
		}
		if prof != nil {
			if b.risk.ExitIP == "" {
				b.risk.ExitIP = prof.ExitIP
			}
			if b.risk.Subnet24 == "" {
				b.risk.Subnet24 = prof.ExitSubnet24
			}
			if b.risk.CountryCode == "" {
				b.risk.CountryCode = prof.CountryCode
			}
			if b.risk.IPType == "" || b.risk.IPType == domain.ProxyIPTypeUnknown {
				b.risk.IPType = prof.IPType
			}
		}
		if _, dup := b.seen[acc.ID]; dup {
			return
		}
		b.seen[acc.ID] = struct{}{}
		b.risk.AccountCount++
		b.risk.AccountIDs = append(b.risk.AccountIDs, acc.ID)
		b.risk.AccountEmails = append(b.risk.AccountEmails, emailFor(acc.ID))
	}

	for _, acc := range accounts {
		var profPtr *domain.ProxyEgressProfile
		if p, ok := profileByAccount[acc.ID]; ok {
			cp := p
			profPtr = &cp
		}
		isDirect := (acc.Proxy == nil || !acc.Proxy.Enabled) && strings.TrimSpace(netproxy.DefaultEgress().Endpoint) == ""
		egressKey := "direct"
		if profPtr != nil && strings.TrimSpace(profPtr.ExitIP) != "" {
			egressKey = profPtr.ExitIP
		} else if profPtr != nil && strings.TrimSpace(profPtr.RouteFingerprint) != "" {
			egressKey = profPtr.RouteFingerprint
		} else if !isDirect {
			if identity, err := s.egressIdentityForAccount(acc); err == nil {
				egressKey = identity.Fingerprint()
			}
		}
		addToBucket(egressBuckets, egressKey, acc, profPtr, isDirect)

		if profPtr != nil && strings.TrimSpace(profPtr.ExitSubnet24) != "" {
			subnetKey := strings.TrimSpace(profPtr.ExitSubnet24)
			addToBucket(subnetBuckets, subnetKey, acc, profPtr, isDirect)
			subnetBuckets[subnetKey].risk.Subnet24 = subnetKey
		}
	}

	// 若未实现 ListAccounts，仅基于 profiles 也可形成出口与网段聚簇
	if len(accounts) == 0 && len(profiles) > 0 {
		for _, p := range profiles {
			cp := p
			acc := domain.Account{ID: p.AccountID}
			egressKey := strings.TrimSpace(p.ExitIP)
			if egressKey == "" {
				egressKey = strings.TrimSpace(p.RouteFingerprint)
			}
			if egressKey == "" {
				egressKey = "direct"
			}
			isDirect := egressKey == "direct"
			addToBucket(egressBuckets, egressKey, acc, &cp, isDirect)
			if strings.TrimSpace(p.ExitSubnet24) != "" {
				addToBucket(subnetBuckets, strings.TrimSpace(p.ExitSubnet24), acc, &cp, isDirect)
				subnetBuckets[strings.TrimSpace(p.ExitSubnet24)].risk.Subnet24 = strings.TrimSpace(p.ExitSubnet24)
			}
		}
	}

	for _, b := range egressBuckets {
		if b.risk.AccountCount < 2 {
			continue
		}
		b.risk.Severity = domain.RiskSeverityWarn
		if b.risk.AccountCount >= 5 || (b.risk.IsDirect && b.risk.AccountCount >= 3) {
			b.risk.Severity = domain.RiskSeverityCritical
		}
		graph.EgressClusters = append(graph.EgressClusters, b.risk)
	}
	sort.Slice(graph.EgressClusters, func(i, j int) bool {
		if graph.EgressClusters[i].AccountCount != graph.EgressClusters[j].AccountCount {
			return graph.EgressClusters[i].AccountCount > graph.EgressClusters[j].AccountCount
		}
		return graph.EgressClusters[i].EgressKey < graph.EgressClusters[j].EgressKey
	})

	for _, b := range subnetBuckets {
		if b.risk.AccountCount < 2 {
			continue
		}
		b.risk.Severity = domain.RiskSeverityWarn
		if b.risk.AccountCount >= 5 {
			b.risk.Severity = domain.RiskSeverityCritical
		}
		graph.SubnetClusters = append(graph.SubnetClusters, b.risk)
	}
	sort.Slice(graph.SubnetClusters, func(i, j int) bool {
		if graph.SubnetClusters[i].AccountCount != graph.SubnetClusters[j].AccountCount {
			return graph.SubnetClusters[i].AccountCount > graph.SubnetClusters[j].AccountCount
		}
		return graph.SubnetClusters[i].Subnet24 < graph.SubnetClusters[j].Subnet24
	})

	// 3. 五维 GeoIP 错配 / 机房风险（优先从已批量拉取的 familyRows 提取国别/分区，未命中再轻量回退单查）
	familyRowByAccount := make(map[int64]store.FamilyOverviewRow, len(familyRows))
	for _, row := range familyRows {
		familyRowByAccount[row.AccountID] = row
	}
	for _, p := range validProfiles {
		if p.MatchStatus != domain.GeoMatchStatusRegionMismatch &&
			p.MatchStatus != domain.GeoMatchStatusDatacenterRisk &&
			p.IPType != domain.ProxyIPTypeDatacenter {
			continue
		}
		matchStatus := p.MatchStatus
		if matchStatus == "" || matchStatus == domain.GeoMatchStatusUnknown {
			matchStatus = domain.GeoMatchStatusDatacenterRisk
		}
		accountRegion := ""
		accountCountry := ""
		if p.AccountID > 0 {
			if row, ok := familyRowByAccount[p.AccountID]; ok {
				accountRegion, accountCountry = regionCountryFromFamilyRow(row)
			}
			if accountRegion == "" {
				accountRegion = s.resolveAccountNativeRegion(ctx, p.AccountID)
			}
			if accountCountry == "" {
				accountCountry = s.resolveAccountCountryCode(ctx, p.AccountID, accountRegion)
			}
		}
		graph.GeoMismatches = append(graph.GeoMismatches, domain.GeoMismatchRisk{
			AccountID:      p.AccountID,
			Email:          emailFor(p.AccountID),
			AccountRegion:  accountRegion,
			AccountCountry: accountCountry,
			ExitIP:         p.ExitIP,
			ExitCountry:    p.CountryCode,
			ExitTimezone:   p.Timezone,
			IPType:         p.IPType,
			ASOrg:          p.ASOrg,
			MatchStatus:    matchStatus,
			MatchDetail:    p.MatchDetail,
		})
	}
	sort.Slice(graph.GeoMismatches, func(i, j int) bool {
		pi := geoMismatchPriority(graph.GeoMismatches[i].MatchStatus)
		pj := geoMismatchPriority(graph.GeoMismatches[j].MatchStatus)
		if pi != pj {
			return pi < pj
		}
		return graph.GeoMismatches[i].AccountID < graph.GeoMismatches[j].AccountID
	})

	// Reprovision uses a seven-day window; velocity is per operation over 24 hours.
	cutoff24h := now.Add(-24 * time.Hour)
	type reprovStat struct {
		count7d         int
		count24h        int
		lastReason      string
		lastAt          time.Time
		nonFirstOrError bool
	}
	type velStat struct {
		count24h int
		opKind   string
		lastAt   time.Time
	}
	type velocityKey struct {
		accountID int64
		kind      string
	}
	reprovStats := make(map[int64]*reprovStat)
	velStats := make(map[velocityKey]*velStat)

	for _, ev := range events7d {
		switch ev.Kind {
		case domain.AntiBanEventKindReprovision:
			st := reprovStats[ev.AccountID]
			if st == nil {
				st = &reprovStat{}
				reprovStats[ev.AccountID] = st
			}
			st.count7d++
			if !ev.CreatedAt.Before(cutoff24h) {
				st.count24h++
			}
			if ev.Reason != "first_provision" || strings.TrimSpace(ev.Detail) != "" {
				st.nonFirstOrError = true
			}
			if ev.CreatedAt.After(st.lastAt) {
				st.lastAt = ev.CreatedAt
				st.lastReason = ev.Reason
			}
		case domain.AntiBanEventKindSensitiveOp, domain.AntiBanEventKindGiftCardRedeem,
			domain.AntiBanEventKindICloudPlusSub, domain.AntiBanEventKindFamilyChange:
			if hasVelocityCounts || ev.CreatedAt.Before(cutoff24h) {
				continue
			}
			key := velocityKey{ev.AccountID, ev.Kind}
			st := velStats[key]
			if st == nil {
				st = &velStat{}
				velStats[key] = st
			}
			st.count24h++
			if ev.CreatedAt.After(st.lastAt) {
				st.lastAt = ev.CreatedAt
				st.opKind = ev.Reason
			}
		}
	}
	if hasVelocityCounts {
		items, err := velocityRepo.ListSensitiveVelocityCounts(ctx, cutoff24h)
		if err != nil {
			return graph, err
		}
		for _, item := range items {
			velStats[velocityKey{item.AccountID, item.Kind}] = &velStat{
				count24h: item.Count24h, opKind: item.LastReason, lastAt: item.LastAt.UTC(),
			}
		}
	}

	dailyLimit := policy.ReprovisionDailyLimit
	if dailyLimit <= 0 {
		dailyLimit = domain.DefaultAntiBanPolicy().ReprovisionDailyLimit
	}
	for acctID, st := range reprovStats {
		if st.count7d == 1 && !st.nonFirstOrError {
			continue
		}
		if st.count7d <= 2 && st.count24h < dailyLimit {
			continue
		}
		sev := domain.RiskSeverityWarn
		if st.count24h >= dailyLimit || st.count7d >= 4 {
			sev = domain.RiskSeverityCritical
		}
		graph.ReprovisionAlerts = append(graph.ReprovisionAlerts, domain.ReprovisionAlert{
			AccountID:  acctID,
			Email:      emailFor(acctID),
			Count7d:    st.count7d,
			Count24h:   st.count24h,
			LastReason: st.lastReason,
			LastAt:     st.lastAt,
			Severity:   sev,
		})
	}
	sort.Slice(graph.ReprovisionAlerts, func(i, j int) bool {
		if graph.ReprovisionAlerts[i].Count24h != graph.ReprovisionAlerts[j].Count24h {
			return graph.ReprovisionAlerts[i].Count24h > graph.ReprovisionAlerts[j].Count24h
		}
		if graph.ReprovisionAlerts[i].Count7d != graph.ReprovisionAlerts[j].Count7d {
			return graph.ReprovisionAlerts[i].Count7d > graph.ReprovisionAlerts[j].Count7d
		}
		return graph.ReprovisionAlerts[i].AccountID < graph.ReprovisionAlerts[j].AccountID
	})

	for key, st := range velStats {
		warnAt, criticalAt := 3, 6
		if key.kind == domain.AntiBanEventKindSensitiveOp {
			warnAt, criticalAt = 4, 8
		}
		if st.count24h < warnAt {
			continue
		}
		opKind := key.kind
		if key.kind == domain.AntiBanEventKindSensitiveOp && strings.TrimSpace(st.opKind) != "" {
			opKind = strings.TrimSpace(st.opKind)
		}
		sev := domain.RiskSeverityWarn
		if st.count24h >= criticalAt {
			sev = domain.RiskSeverityCritical
		}
		graph.VelocityAlerts = append(graph.VelocityAlerts, domain.SensitiveVelocityAlert{
			AccountID: key.accountID,
			Email:     emailFor(key.accountID),
			OpKind:    opKind,
			Count24h:  st.count24h,
			LastAt:    st.lastAt,
			Severity:  sev,
		})
	}
	sort.Slice(graph.VelocityAlerts, func(i, j int) bool {
		if graph.VelocityAlerts[i].Count24h != graph.VelocityAlerts[j].Count24h {
			return graph.VelocityAlerts[i].Count24h > graph.VelocityAlerts[j].Count24h
		}
		if graph.VelocityAlerts[i].AccountID != graph.VelocityAlerts[j].AccountID {
			return graph.VelocityAlerts[i].AccountID < graph.VelocityAlerts[j].AccountID
		}
		return graph.VelocityAlerts[i].OpKind < graph.VelocityAlerts[j].OpKind
	})

	// 5. FamilyContagion（冻结成员牵连同家庭组半径）
	type familyGroupBucket struct {
		organizerID    int64
		organizerEmail string
		memberRows     []store.FamilyOverviewRow
		maxMembers     int
		observingIDs   []int64
		observation    FamilyRiskObservation
	}
	familyBuckets := make(map[string]*familyGroupBucket)
	for _, row := range familyRows {
		if row.Snapshot == nil {
			continue
		}
		groupKey := strings.TrimSpace(row.Snapshot.FamilyGroupKey)
		if groupKey == "" {
			continue
		}
		b := familyBuckets[groupKey]
		if b == nil {
			b = &familyGroupBucket{}
			familyBuckets[groupKey] = b
		}
		b.memberRows = append(b.memberRows, row)
		if row.Snapshot.Organizer {
			b.organizerID = row.AccountID
			b.organizerEmail = row.Email
		}
		if row.Snapshot.MembersCount > b.maxMembers {
			b.maxMembers = row.Snapshot.MembersCount
		}
	}
	s.antiBan.familyObservationMu.Lock()
	for id, obs := range s.antiBan.familyObservations {
		if !now.Before(obs.ObserveUntil) {
			delete(s.antiBan.familyObservations, id)
			continue
		}
		if obs.FamilyID == "" {
			continue
		}
		b := familyBuckets[obs.FamilyID]
		if b == nil {
			b = &familyGroupBucket{}
			familyBuckets[obs.FamilyID] = b
		}
		b.observingIDs = append(b.observingIDs, id)
		if obs.ObserveUntil.After(b.observation.ObserveUntil) ||
			(obs.ObserveUntil.Equal(b.observation.ObserveUntil) && obs.TriggerAccountID < b.observation.TriggerAccountID) {
			b.observation = obs
		}
	}
	s.antiBan.familyObservationMu.Unlock()
	for _, b := range familyBuckets {
		var (
			frozenIDs    = []int64{}
			frozenEmails = []string{}
			orgFrozen    bool
		)
		for _, row := range b.memberRows {
			if _, isFrozen := frozenByAccount[row.AccountID]; !isFrozen {
				continue
			}
			frozenIDs = append(frozenIDs, row.AccountID)
			email := row.Email
			if email == "" {
				email = emailFor(row.AccountID)
			}
			frozenEmails = append(frozenEmails, email)
			if row.AccountID == b.organizerID {
				orgFrozen = true
			}
		}
		if len(frozenIDs) == 0 && len(b.observingIDs) == 0 {
			continue
		}
		blastRadius := max(len(b.memberRows), b.maxMembers, len(b.observingIDs))
		orgID := b.organizerID
		orgEmail := b.organizerEmail
		if orgID == 0 && len(b.memberRows) > 0 {
			orgID = b.memberRows[0].AccountID
			orgEmail = b.memberRows[0].Email
		}
		sev := domain.RiskSeverityWarn
		if orgFrozen || len(frozenIDs) >= 2 {
			sev = domain.RiskSeverityCritical
		}
		risk := domain.FamilyContagionRisk{
			OrganizerID:        orgID,
			OrganizerEmail:     orgEmail,
			FrozenMemberIDs:    frozenIDs,
			FrozenMemberEmails: frozenEmails,
			BlastRadiusCount:   blastRadius,
			Severity:           sev,
		}
		if len(b.observingIDs) > 0 {
			slices.Sort(b.observingIDs)
			risk.ObserveUntil = &b.observation.ObserveUntil
			risk.ObserveReason = b.observation.ReasonCode
			risk.ObservingAccountIDs = b.observingIDs
		}
		graph.FamilyContagion = append(graph.FamilyContagion, risk)
	}
	sort.Slice(graph.FamilyContagion, func(i, j int) bool {
		if graph.FamilyContagion[i].Severity != graph.FamilyContagion[j].Severity {
			return graph.FamilyContagion[i].Severity == domain.RiskSeverityCritical
		}
		if graph.FamilyContagion[i].BlastRadiusCount != graph.FamilyContagion[j].BlastRadiusCount {
			return graph.FamilyContagion[i].BlastRadiusCount > graph.FamilyContagion[j].BlastRadiusCount
		}
		return graph.FamilyContagion[i].OrganizerID < graph.FamilyContagion[j].OrganizerID
	})

	// 7. WarmupSummary（无 N+1 批量聚合）
	for _, acc := range accounts {
		var tsPtr *time.Time
		if ts, ok := trustedSinceMap[acc.ID]; ok && !ts.IsZero() {
			cp := ts
			tsPtr = &cp
		}
		ex := exemptions[acc.ID]
		st := evaluateAccountWarmup(acc.ID, policy, tsPtr, ex, now)
		switch st.StageLabel {
		case domain.WarmupStageLabelExempt:
			graph.WarmupSummary.ExemptCount++
		case domain.WarmupStageLabelColdStart:
			graph.WarmupSummary.Stage0Count++
		case domain.WarmupStageLabelRamping:
			graph.WarmupSummary.Stage1Count++
		default:
			graph.WarmupSummary.Stage2Count++
		}
	}

	return graph, nil
}

func (s *Service) hardwareClusters(devices []domain.NativeDevice, accounts map[int64]domain.Account, emailFor func(int64) string) []domain.HardwareClusterRisk {
	type hardwareKey struct{ kind, value string }
	groups := make(map[hardwareKey]map[int64]struct{})
	for _, device := range devices {
		if !accounts[device.AccountID].Enabled || device.DeviceCiphertext == "" {
			continue
		}
		secrets, err := s.cipher.DecryptNativeDevice(device.AccountID, device.DeviceCiphertext)
		if err != nil {
			continue
		}
		keys := [...]hardwareKey{
			{"serial", strings.ToUpper(strings.TrimSpace(secrets.SerialNumber))},
			{"device_id", canonicalHardwareDeviceID(secrets.IdentifierB64)},
		}
		for _, key := range keys {
			if key.value == "" {
				continue
			}
			if groups[key] == nil {
				groups[key] = make(map[int64]struct{})
			}
			groups[key][device.AccountID] = struct{}{}
		}
	}
	clusters := []domain.HardwareClusterRisk{}
	for key, members := range groups {
		if len(members) < 2 {
			continue
		}
		prefix := key.kind
		if prefix == "device_id" {
			prefix = "device"
		}
		masked := prefix + ":****"
		value := []rune(key.value)
		if len(value) > 4 {
			masked += string(value[len(value)-4:])
		}
		cluster := domain.HardwareClusterRisk{
			Kind: key.kind, HardwareKey: masked, AccountCount: len(members),
			AccountIDs: make([]int64, 0, len(members)), AccountEmails: make([]string, 0, len(members)),
			Severity: domain.RiskSeverityCritical,
		}
		for id := range members {
			cluster.AccountIDs = append(cluster.AccountIDs, id)
		}
		slices.Sort(cluster.AccountIDs)
		for _, id := range cluster.AccountIDs {
			cluster.AccountEmails = append(cluster.AccountEmails, emailFor(id))
		}
		clusters = append(clusters, cluster)
	}
	sort.Slice(clusters, func(i, j int) bool {
		a, b := clusters[i], clusters[j]
		if a.HardwareKey != b.HardwareKey {
			return a.HardwareKey < b.HardwareKey
		}
		return slices.Compare(a.AccountIDs, b.AccountIDs) < 0
	})
	return clusters
}

func canonicalHardwareDeviceID(value string) string {
	value = strings.TrimSpace(value)
	raw := strings.TrimRight(value, "=")
	for _, encoding := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		if decoded, err := encoding.Strict().DecodeString(raw); err == nil && len(decoded) > 0 {
			return base64.RawStdEncoding.EncodeToString(decoded)
		}
	}
	return value
}

func regionCountryFromFamilyRow(row store.FamilyOverviewRow) (region string, countryCode string) {
	if sf := normalizeStoreFrontPrefix6(row.StoreFront); sf != "" {
		if cc, _ := applenative.StorefrontMarket(sf); cc != "" {
			countryCode = normalizeMarketCountryCode(cc)
		}
	}
	if countryCode == "" {
		if cc := normalizeMarketCountryCode(row.PlusCountryCode); cc != "" {
			countryCode = cc
		}
	}
	if countryCode == "" {
		if sf := normalizeStoreFrontPrefix6(row.PlusStoreFrontPrefix); sf != "" {
			if cc, _ := applenative.StorefrontMarket(sf); cc != "" {
				countryCode = normalizeMarketCountryCode(cc)
			}
		}
	}
	if strings.EqualFold(countryCode, "CN") {
		region = "cn"
	} else if countryCode != "" {
		region = "global"
	}
	return region, countryCode
}

func geoMismatchPriority(status string) int {
	switch status {
	case domain.GeoMatchStatusRegionMismatch:
		return 0
	case domain.GeoMatchStatusDatacenterRisk:
		return 1
	default:
		return 2
	}
}
