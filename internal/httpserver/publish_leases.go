package httpserver

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type aliasLightCachedStore interface {
	GetAliasLightCached(ctx context.Context, id int64) (domain.Alias, error)
}

type accountLightCachedStore interface {
	GetAccountLightCached(ctx context.Context, id int64) (domain.Account, error)
}

type singleRuntimeInstanceStore interface {
	IsSingleRuntimeInstance() bool
	TryAcquireLocalPublishLease(scopes []string, deadline time.Time) (release func(), acquired bool, draining bool)
	BeginLocalPublishDrain(scopes []string) func()
	WaitLocalPublishDrain(ctx context.Context, scopes []string) error
}

var (
	_ aliasLightCachedStore      = (*store.Store)(nil)
	_ accountLightCachedStore    = (*store.Store)(nil)
	_ singleRuntimeInstanceStore = (*store.Store)(nil)
)

func (s *Server) getAliasLightCached(ctx context.Context, id int64) (domain.Alias, error) {
	if s == nil || s.store == nil {
		return domain.Alias{}, store.ErrNotFound
	}
	if cached, ok := any(s.store).(aliasLightCachedStore); ok {
		return cached.GetAliasLightCached(ctx, id)
	}
	return s.store.GetAlias(ctx, id)
}

func (s *Server) getAccountLightCached(ctx context.Context, id int64) (domain.Account, error) {
	if s == nil || s.store == nil {
		return domain.Account{}, store.ErrNotFound
	}
	if cached, ok := any(s.store).(accountLightCachedStore); ok {
		return cached.GetAccountLightCached(ctx, id)
	}
	return s.store.GetAccount(ctx, id)
}

func (s *Server) isSingleRuntimeInstance() bool {
	if s == nil || s.store == nil {
		return false
	}
	return s.store.IsSingleRuntimeInstance()
}

func isReadOnlyPublicPublicationRoute(c *gin.Context, admin bool) bool {
	if admin || c == nil || c.Request == nil || c.Request.Method != http.MethodGet {
		return false
	}
	switch c.FullPath() {
	case "/api/v1/otp",
		"/api/v1/mail/latest",
		"/api/v1/mail/recent",
		"/api/v1/mail/recent/",
		"/api/v1/inbox",
		"/inbox/view",
		"/api/v1/pool/leases/:leaseID/code",
		"/api/v1/pool/quota",
		"/api/v1/pool/capabilities",
		"/api/v1/pool/intents/:intent_id",
		"/api/v1/pool/intents/:intentID":
		return true
	}
	return false
}

func (s *Server) tryAcquireLocalPublishLease(scopes []string, deadline time.Time) (release func(), acquired bool, draining bool) {
	if s == nil || s.store == nil {
		return nil, false, false
	}
	s.publicationDrainMu.RLock()
	if s.publicationsDrainingLocked(scopes) {
		s.publicationDrainMu.RUnlock()
		return nil, false, true
	}
	release, acquired, draining = s.store.TryAcquireLocalPublishLease(scopes, deadline)
	s.publicationDrainMu.RUnlock()
	return release, acquired, draining
}

func (s *Server) waitLocalPublishDrain(ctx context.Context, scopes []string) error {
	if s == nil || s.store == nil {
		return nil
	}
	return s.store.WaitLocalPublishDrain(ctx, scopes)
}

func (s *Server) waitPublicationDrain(ctx context.Context, scope string) error {
	if s == nil || s.store == nil {
		return nil
	}
	return s.store.WaitPublicationDrain(ctx, scope)
}

const publishWriteTimeout = 5 * time.Second
const publicationProjectKey = "publication_project"
const publicationCommittedKey = "publication_committed"
const publicationDetachedAdmissionKey = "publication_detached_admission"
const publicationAliasesKey = "publication_aliases"
const publicationLeasesKey = "publication_leases"
const publicationGenerationKey = "publication_generation"
const publicationPermitKey = "publication_permit"

type publicationPermit struct {
	deadline      time.Time
	controller    *http.ResponseController
	writeFinished bool
	release       func()
}

type publicationProject struct {
	id, key           string
	aliasID, revision int64
}

// Hold the completed payload until authorization and the drain are checked.
// Flush remains buffered; these credential endpoints do not stream events.
type credentialResponseBuffer struct {
	gin.ResponseWriter
	body    bytes.Buffer
	status  int
	written bool
}

func (w *credentialResponseBuffer) WriteHeader(code int) {
	if !w.written && code > 0 {
		w.status = code
	}
}
func (w *credentialResponseBuffer) WriteHeaderNow() { w.written = true }
func (w *credentialResponseBuffer) Write(p []byte) (int, error) {
	w.written = true
	return w.body.Write(p)
}
func (w *credentialResponseBuffer) WriteString(p string) (int, error) {
	w.written = true
	return w.body.WriteString(p)
}
func (w *credentialResponseBuffer) Status() int { return w.status }
func (w *credentialResponseBuffer) Size() int {
	if !w.written {
		return -1
	}
	return w.body.Len()
}
func (w *credentialResponseBuffer) Written() bool               { return w.written }
func (w *credentialResponseBuffer) Flush()                      { w.written = true }
func (w *credentialResponseBuffer) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *Server) rememberPublicationAlias(c *gin.Context, alias domain.Alias) {
	if c == nil {
		return
	}
	v, exists := c.Get(publicationAliasesKey)
	aliases := map[int64]domain.Alias{}
	if exists {
		aliases = v.(map[int64]domain.Alias)
	}
	if _, exists = aliases[alias.ID]; !exists {
		aliases[alias.ID] = alias
	}
	c.Set(publicationAliasesKey, aliases)
}

func (s *Server) rememberPublicationLease(c *gin.Context, lease store.PoolLease) {
	v, exists := c.Get(publicationLeasesKey)
	leases := map[string]store.PoolLease{}
	if exists {
		leases = v.(map[string]store.PoolLease)
	}
	leases[lease.ID] = lease
	c.Set(publicationLeasesKey, leases)
}

func (s *Server) rememberPublicationProject(c *gin.Context, clientID string, aliasID int64) error {
	if _, exists := c.Get(publicationProjectKey); exists {
		return nil
	}
	key, revision, err := s.store.PoolProjectPublicationIdentity(c.Request.Context(), clientID, aliasID)
	if err == nil {
		c.Set(publicationProjectKey, publicationProject{id: clientID, key: key, aliasID: aliasID, revision: revision})
	}
	return err
}

func (s *Server) publishCredentialResponse(c *gin.Context, admin bool) {
	original := c.Writer
	buffer := &credentialResponseBuffer{ResponseWriter: original, status: http.StatusOK}
	var (
		generation    int64
		generationErr error
	)
	if admin {
		generation, generationErr = s.store.PublicationGeneration(c.Request.Context())
	} else {
		generation, generationErr = s.store.PublicationGenerationCached(c.Request.Context())
	}
	if generationErr != nil {
		if admin {
			s.writeAdminAPIInternalError(c, generationErr)
		} else {
			s.writeAPIError(c, 503, "DATABASE_UNAVAILABLE", "数据库暂不可用")
		}
		c.Abort()
		return
	}
	c.Set(publicationGenerationKey, generation)
	c.Writer = buffer
	defer func() {
		if v, ok := c.Get(publicationPermitKey); ok {
			v.(*publicationPermit).release()
		}
		c.Writer = original
	}()
	c.Next()
	detached, _ := c.Get(publicationDetachedAdmissionKey)
	if c.Request.Context().Err() != nil {
		if detached != true {
			return
		}
		detachedReq := c.Request
		detachedCtx, cancelDetached := context.WithTimeout(context.WithoutCancel(detachedReq.Context()), publishWriteTimeout)
		defer func() {
			cancelDetached()
			c.Request = detachedReq
		}()
		c.Request = detachedReq.WithContext(detachedCtx)
	}
	c.Writer = original
	// A committing management action publishes its own transaction result.
	committed, _ := c.Get(publicationCommittedKey)
	revokesOwnSession := strings.HasSuffix(c.FullPath(), "/auth/logout") ||
		strings.HasSuffix(c.FullPath(), "/auth/password") ||
		strings.HasSuffix(c.FullPath(), "/admin/grants")
	if committed == true && revokesOwnSession || buffer.status >= 400 {
		original.WriteHeader(buffer.status)
		_, writeErr := original.Write(buffer.body.Bytes())
		if v, ok := c.Get(publicationPermitKey); ok {
			permit := v.(*publicationPermit)
			flushErr := permit.controller.Flush()
			permit.writeFinished = writeErr == nil && flushErr == nil && time.Now().Before(permit.deadline)
		}
		return
	}
	permit, ok := s.acquireCredentialPublication(c, admin)
	if !ok {
		return
	}
	if !s.publicationAuthorized(c, admin) || !time.Now().Before(permit.deadline) {
		s.rejectCredentialPublication(c, admin)
		return
	}
	original.WriteHeader(buffer.status)
	_, writeErr := original.Write(buffer.body.Bytes())
	flushErr := permit.controller.Flush()
	permit.writeFinished = writeErr == nil && flushErr == nil && time.Now().Before(permit.deadline)
}

func (s *Server) publicationScopes(c *gin.Context, admin bool) []string {
	scopes := []string{}
	if binding := mustBinding(c); binding.Alias.ID > 0 {
		s.rememberPublicationAlias(c, binding.Alias)
	}
	if v, ok := c.Get(publicationAliasesKey); ok {
		for id := range v.(map[int64]domain.Alias) {
			scopes = append(scopes, "alias:"+strconv.FormatInt(id, 10))
		}
	}
	if v, ok := c.Get("pool_client"); ok {
		scopes = append(scopes, "client:"+v.(store.PoolClient).ID)
	}
	if v, ok := c.Get(publicationProjectKey); ok {
		scopes = append(scopes, "client:"+v.(publicationProject).id)
	}
	scopes = append(scopes, s.adminProjectPublicationScopes(c)...)
	if admin {
		scopes = append(scopes, "admin:"+strconv.FormatInt(mustSession(c).AdminID, 10))
	}
	if len(scopes) == 0 {
		scopes = append(scopes, "public")
	}
	return scopes
}

// Acquire before an irreversible operation and retain the permit through write.
func (s *Server) acquireCredentialPublication(c *gin.Context, admin bool) (*publicationPermit, bool) {
	if v, ok := c.Get(publicationPermitKey); ok {
		return v.(*publicationPermit), true
	}
	scopes := s.publicationScopes(c, admin)
	if s.publicationsDraining(scopes) {
		s.rejectCredentialPublication(c, admin)
		return nil, false
	}
	deadline := time.Now().Add(publishWriteTimeout)
	publishCtx, cancelPublish := context.WithDeadline(c.Request.Context(), deadline)
	publishRequest := c.Request
	c.Request = c.Request.WithContext(publishCtx)
	controller := http.NewResponseController(publicationTransport(c.Writer))
	deadlineErr := controller.SetWriteDeadline(deadline)
	if deadlineErr != nil && !(errors.Is(deadlineErr, http.ErrNotSupported) && memoryResponseRecorder(c.Writer)) {
		cancelPublish()
		c.Request = publishRequest
		s.writeAPIError(c, 503, "PUBLICATION_UNAVAILABLE", "响应连接已结束")
		return nil, false
	}
	// The database lease protects the bounded write after the local guard ends.
	if s.credentialRotationMu.RLockContext(publishCtx) != nil {
		cancelPublish()
		if admin {
			s.rejectCredentialPublication(c, true)
		} else {
			s.writeAPIError(c, http.StatusServiceUnavailable, "PUBLICATION_UNAVAILABLE", "响应许可等待超时")
		}
		c.Request = publishRequest
		return nil, false
	}
	unlockGuard := sync.OnceFunc(s.credentialRotationMu.RUnlock)
	defer unlockGuard()

	var releaseInFlight func()
	if isReadOnlyPublicPublicationRoute(c, admin) && s.store != nil {
		if releaseLocal, acquired, draining := s.tryAcquireLocalPublishLease(scopes, deadline); acquired {
			releaseInFlight = releaseLocal
		} else if draining {
			unlockGuard()
			cancelPublish()
			c.Request = publishRequest
			s.rejectCredentialPublication(c, admin)
			return nil, false
		}
	}
	if releaseInFlight == nil {
		lease, err := s.store.AcquirePublishLease(c.Request.Context(), scopes, deadline)
		if err != nil {
			timedOut := errors.Is(err, context.DeadlineExceeded) || publishCtx.Err() != nil
			unlockGuard()
			if timedOut {
				cancelPublish()
				if admin {
					s.rejectCredentialPublication(c, true)
				} else {
					s.writeAPIError(c, http.StatusServiceUnavailable, "PUBLICATION_UNAVAILABLE", "响应许可等待超时")
				}
			} else if errors.Is(err, store.ErrPublicationDraining) {
				s.rejectCredentialPublication(c, admin)
			} else if admin {
				s.writeAdminAPIInternalError(c, err)
			} else {
				s.writeAPIError(c, 503, "DATABASE_UNAVAILABLE", "数据库暂不可用")
			}
			cancelPublish()
			c.Request = publishRequest
			return nil, false
		}
		releaseInFlight = sync.OnceFunc(func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_ = s.store.ReleasePublishLease(ctx, lease)
		})
	}
	permit := &publicationPermit{deadline: deadline, controller: controller}
	// The lease (or local in-flight count on a single runtime instance) remains
	// visible to every drain until after the response finishes. Releasing the
	// process guard first prevents slow transports and cleanup from blocking
	// unrelated local credential operations.
	permit.release = sync.OnceFunc(func() {
		releaseInFlight()
		if deadlineErr == nil && permit.writeFinished {
			_ = controller.SetWriteDeadline(time.Time{})
		}
		cancelPublish()
		c.Request = publishRequest
	})
	c.Set(publicationPermitKey, permit)
	var (
		currentGeneration int64
		currentErr        error
	)
	if admin {
		currentGeneration, currentErr = s.store.PublicationGeneration(c.Request.Context())
	} else {
		currentGeneration, currentErr = s.store.PublicationGenerationCached(c.Request.Context())
	}
	generation, _ := c.Get(publicationGenerationKey)
	committed, _ := c.Get(publicationCommittedKey)
	if currentErr != nil || (committed != true && generation != nil && currentGeneration != generation.(int64)) || !s.publicationAuthorized(c, admin) || !time.Now().Before(deadline) {
		unlockGuard()
		releaseInFlight()
		s.rejectCredentialPublication(c, admin)
		return nil, false
	}
	unlockGuard()
	return permit, true
}

// A recorder has no socket or network wait. Every network writer must support
// the deadline; silently accepting an unsupported transport would break drain.
func memoryResponseRecorder(w http.ResponseWriter) bool {
	_, ok := publicationTransport(w).(*httptest.ResponseRecorder)
	return ok
}

func publicationTransport(w http.ResponseWriter) http.ResponseWriter {
	for {
		unwrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return w
		}
		w = unwrapper.Unwrap()
	}
}

func (s *Server) rejectCredentialPublication(c *gin.Context, admin bool) {
	c.Abort()
	c.Writer.Header().Del("Content-Length")
	c.Writer.Header().Del("Content-Disposition")
	c.Writer.Header().Del("Content-Type")
	c.Writer.Header().Del("Location")
	if admin {
		expired := c.Request.Context().Err() != nil
		if expired {
			request := c.Request
			ctx, cancel := context.WithTimeout(context.WithoutCancel(request.Context()), 2*time.Second)
			defer cancel()
			defer func() { c.Request = request }()
			c.Request = request.WithContext(ctx)
		}
		authorized, err := s.publicationAdminAuthorized(c)
		if expired && (err != nil || authorized) {
			writeAdminAPIError(c, http.StatusServiceUnavailable, "PUBLICATION_UNAVAILABLE", "响应许可等待超时")
		} else if err != nil {
			s.writeAdminAPIInternalError(c, err)
		} else if !authorized {
			s.clearSessionCookies(c)
			writeAdminAPIError(c, 401, "SESSION_EXPIRED", "登录会话或当前权限已更新")
		} else {
			writeAdminAPIError(c, 409, "CREDENTIAL_ROTATION_IN_PROGRESS", "目标凭据已更新或正在轮换，请稍后重试")
		}
		return
	}
	s.writeAPIError(c, 401, "INVALID_API_KEY", "访问凭据已更新或正在轮换")
}

func (s *Server) publicationAdminAuthorized(c *gin.Context) (bool, error) {
	ctx := c.Request.Context()
	raw, err := c.Cookie(sessionCookie)
	if err != nil {
		return false, nil
	}
	current, err := s.store.GetSessionByHash(ctx, secure.HashToken(raw))
	previous := mustSession(c)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if current.AdminID != previous.AdminID || current.PasswordVersion != previous.PasswordVersion {
		return false, nil
	}
	if old, ok := c.Get(adminGrantSnapshotKey); ok {
		var grantRepo adminGrantRepository = s.store
		if repoVal, hasRepo := c.Get("admin_grant_repository"); hasRepo && repoVal != nil {
			if typedRepo, okRepo := repoVal.(adminGrantRepository); okRepo && typedRepo != nil {
				grantRepo = typedRepo
			}
		}
		next, err := loadAdminGrantSnapshot(ctx, grantRepo, current.AdminID)
		previous := old.(*adminGrantSnapshot)
		if err != nil {
			return false, err
		}
		if previous.configured != next.configured || !reflect.DeepEqual(previous.permissions, next.permissions) {
			return false, nil
		}
	}
	return true, nil
}

func (s *Server) publicationAuthorized(c *gin.Context, admin bool) bool {
	ctx := c.Request.Context()
	if admin {
		if authorized, err := s.publicationAdminAuthorized(c); err != nil || !authorized {
			return false
		}
	}
	if v, ok := c.Get(publicationAliasesKey); ok {
		for _, previous := range v.(map[int64]domain.Alias) {
			current, err := s.getAliasLightCached(ctx, previous.ID)
			if err != nil || (!admin && (!current.Enabled || current.AccountDisabled)) || current.Enabled != previous.Enabled || current.AccountDisabled != previous.AccountDisabled || current.AccountID != previous.AccountID || current.CredentialVersion != previous.CredentialVersion || !secure.HashEqual(current.APIKeyHash, previous.APIKeyHash) {
				return false
			}
		}
	}
	if v, ok := c.Get(publicationLeasesKey); ok {
		for _, previous := range v.(map[string]store.PoolLease) {
			current, err := s.store.GetPoolLease(ctx, previous.ID, previous.ClientID)
			if err != nil || current.AliasID != previous.AliasID || current.State != "used" && (current.State != "leased" || !s.now().Before(current.ExpiresAt)) {
				return false
			}
		}
	}
	if v, ok := c.Get(publicationProjectKey); ok {
		previous := v.(publicationProject)
		key, revision, err := s.store.PoolProjectPublicationIdentity(ctx, previous.id, previous.aliasID)
		if err != nil || key != previous.key || revision != previous.revision {
			return false
		}
		if _, err = s.store.VerifyPoolProjectOTPAccess(ctx, previous.id, previous.aliasID); err != nil {
			return false
		}
	}
	if v, ok := c.Get("pool_client"); ok {
		previous := v.(store.PoolClient)
		token, _ := strictBearerToken(c.Request)
		current, err := s.store.AuthenticatePoolClient(ctx, token)
		if err != nil || current.ID != previous.ID {
			return false
		}
		if leaseID := c.Param("leaseID"); leaseID != "" && strings.HasSuffix(c.FullPath(), "/code") {
			lease, err := s.store.GetPoolLease(ctx, leaseID, current.ID)
			if err != nil || lease.State != "used" && (lease.State != "leased" || !s.now().Before(lease.ExpiresAt)) {
				return false
			}
			alias, err := s.getAliasLightCached(ctx, lease.AliasID)
			if err != nil || !alias.Enabled || alias.AccountDisabled {
				return false
			}
		}
	}
	return s.adminProjectPublicationAuthorized(c)
}

// Draining is persisted before waiting. No mutex is retained over the wait.
func (s *Server) drainCredentialPublications(c *gin.Context, scope string) (func(), bool) {
	return s.drainCredentialPublicationScopes(c, true, scope)
}

func (s *Server) drainCredentialPublicationScopes(c *gin.Context, admin bool, rawScopes ...string) (func(), bool) {
	seen := make(map[string]struct{}, len(rawScopes))
	scopes := make([]string, 0, len(rawScopes))
	for _, sc := range rawScopes {
		sc = strings.TrimSpace(sc)
		if sc == "" {
			continue
		}
		if _, ok := seen[sc]; !ok {
			seen[sc] = struct{}{}
			scopes = append(scopes, sc)
		}
	}
	if len(scopes) == 0 {
		return func() {}, true
	}
	sort.Strings(scopes)

	writeDrainErr := func(err error) {
		if errors.Is(err, store.ErrPublicationDraining) {
			if admin {
				writeAdminAPIError(c, 409, "CREDENTIAL_ROTATION_IN_PROGRESS", "凭据更新正在进行，请稍后重试")
			} else {
				s.writeAPIError(c, 409, "CREDENTIAL_ROTATION_IN_PROGRESS", "凭据更新正在进行，请稍后重试")
			}
			return
		}
		if admin {
			s.writeAdminAPIInternalError(c, err)
		} else {
			s.poolError(c, err)
		}
	}

	originalRequest := c.Request
	ctx, cancel := context.WithTimeout(c.Request.Context(), 90*time.Second)
	type acquiredDrain struct {
		scope string
		token string
	}
	acquired := make([]acquiredDrain, 0, len(scopes))
	release := func() {
		clean, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		for i := len(acquired) - 1; i >= 0; i-- {
			item := acquired[i]
			if s.store != nil && item.token != "" {
				_ = s.store.EndPublicationDrain(clean, item.token)
			}
			s.publicationDrainMu.Lock()
			s.publicationDrains[item.scope]--
			if s.publicationDrains[item.scope] <= 0 {
				delete(s.publicationDrains, item.scope)
			}
			s.publicationDrainMu.Unlock()
		}
		cancel()
		c.Request = originalRequest
	}

	deadline := time.Now().Add(95 * time.Second)
	for _, scope := range scopes {
		var token string
		if s.store != nil {
			var err error
			token, err = s.store.BeginPublicationDrain(ctx, scope, deadline)
			if err != nil {
				release()
				writeDrainErr(err)
				return nil, false
			}
		}
		s.publicationDrainMu.Lock()
		if s.publicationDrains == nil {
			s.publicationDrains = make(map[string]int)
		}
		s.publicationDrains[scope]++
		s.publicationDrainMu.Unlock()
		acquired = append(acquired, acquiredDrain{scope: scope, token: token})
	}
	if err := s.waitLocalPublishDrain(ctx, scopes); err != nil {
		release()
		writeDrainErr(err)
		return nil, false
	}
	if s.store != nil {
		for _, item := range acquired {
			if err := s.store.WaitPublicationDrain(ctx, item.scope); err != nil {
				release()
				writeDrainErr(err)
				return nil, false
			}
		}
	}
	c.Request = c.Request.WithContext(ctx)
	return release, true
}

func (s *Server) publicationsDraining(scopes []string) bool {
	s.publicationDrainMu.RLock()
	defer s.publicationDrainMu.RUnlock()
	return s.publicationsDrainingLocked(scopes)
}

func (s *Server) publicationsDrainingLocked(scopes []string) bool {
	if len(s.publicationDrains) == 0 {
		return false
	}
	if s.publicationDrains["*"] > 0 {
		return true
	}
	for _, scope := range scopes {
		if scope == "*" || s.publicationDrains[scope] > 0 {
			return true
		}
	}
	return false
}

type rwWaiter struct {
	ch      chan struct{}
	granted bool
}

// ctxRWMutex 是零轮询、写优先（防写饥饿）、支持 context 立即取消的读写锁。
type ctxRWMutex struct {
	mu            sync.Mutex
	writerHeld    bool
	activeReaders int
	writers       []*rwWaiter
	readers       []*rwWaiter
}

func (m *ctxRWMutex) TryLock() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.writerHeld || m.activeReaders > 0 || len(m.writers) > 0 {
		return false
	}
	m.writerHeld = true
	return true
}

func (m *ctxRWMutex) Lock() { _ = m.LockContext(nil) }

func (m *ctxRWMutex) LockContext(ctx context.Context) error {
	var done <-chan struct{}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		done = ctx.Done()
	}
	m.mu.Lock()
	if !m.writerHeld && m.activeReaders == 0 && len(m.writers) == 0 {
		m.writerHeld = true
		m.mu.Unlock()
		return nil
	}
	w := &rwWaiter{ch: make(chan struct{})}
	m.writers = append(m.writers, w)
	m.mu.Unlock()

	select {
	case <-w.ch:
		return nil
	case <-done:
		m.mu.Lock()
		if w.granted {
			m.writerHeld = false
		} else {
			m.writers = removeWaiter(m.writers, w)
		}
		m.advanceLocked()
		m.mu.Unlock()
		return ctx.Err()
	}
}

func (m *ctxRWMutex) Unlock() {
	m.mu.Lock()
	if !m.writerHeld {
		m.mu.Unlock()
		panic("httpserver: Unlock of unlocked ctxRWMutex")
	}
	m.writerHeld = false
	m.advanceLocked()
	m.mu.Unlock()
}

func (m *ctxRWMutex) TryRLock() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.writerHeld || len(m.writers) > 0 {
		return false
	}
	m.activeReaders++
	return true
}

func (m *ctxRWMutex) RLock() { _ = m.RLockContext(nil) }

func (m *ctxRWMutex) RLockContext(ctx context.Context) error {
	var done <-chan struct{}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		done = ctx.Done()
	}
	m.mu.Lock()
	if !m.writerHeld && len(m.writers) == 0 {
		m.activeReaders++
		m.mu.Unlock()
		return nil
	}
	r := &rwWaiter{ch: make(chan struct{})}
	m.readers = append(m.readers, r)
	m.mu.Unlock()

	select {
	case <-r.ch:
		return nil
	case <-done:
		m.mu.Lock()
		if r.granted {
			m.activeReaders--
			if m.activeReaders == 0 {
				m.advanceLocked()
			}
		} else {
			m.readers = removeWaiter(m.readers, r)
		}
		m.mu.Unlock()
		return ctx.Err()
	}
}

func (m *ctxRWMutex) RUnlock() {
	m.mu.Lock()
	if m.activeReaders <= 0 || m.writerHeld {
		m.mu.Unlock()
		panic("httpserver: RUnlock of unlocked ctxRWMutex")
	}
	m.activeReaders--
	if m.activeReaders == 0 {
		m.advanceLocked()
	}
	m.mu.Unlock()
}

func (m *ctxRWMutex) advanceLocked() {
	if m.writerHeld {
		return
	}
	if len(m.writers) > 0 {
		if m.activeReaders == 0 {
			w := m.writers[0]
			m.writers = removeWaiter(m.writers, w)
			m.writerHeld = true
			w.granted = true
			close(w.ch)
		}
		return
	}
	for i, r := range m.readers {
		m.readers[i] = nil
		r.granted = true
		m.activeReaders++
		close(r.ch)
	}
	m.readers = m.readers[:0]
}

func removeWaiter(queue []*rwWaiter, target *rwWaiter) []*rwWaiter {
	for i, w := range queue {
		if w == target {
			copy(queue[i:], queue[i+1:])
			queue[len(queue)-1] = nil
			return queue[:len(queue)-1]
		}
	}
	return queue
}
