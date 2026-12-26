package httpserver

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
)

type systemDefaultProxyStore interface {
	GetSystemDefaultProxyConfig(context.Context) (domain.SystemDefaultProxyConfig, error)
	SaveSystemDefaultProxyConfig(context.Context, domain.SystemDefaultProxyConfig) (domain.SystemDefaultProxyConfig, error)
}

func (s *Server) defaultProxyStore() systemDefaultProxyStore {
	if s == nil {
		return nil
	}
	if s.systemDefaultProxy != nil {
		return s.systemDefaultProxy
	}
	if s.store != nil {
		return s.store
	}
	return nil
}

type systemDefaultProxyDTO struct {
	Enabled            bool   `json:"enabled"`
	Configured         bool   `json:"configured"`
	UpstreamConfigured bool   `json:"upstream_configured"`
	EndpointMasked     string `json:"endpoint_masked"`
	EndpointHasAuth    bool   `json:"endpoint_has_auth"`
	UpstreamMasked     string `json:"upstream_masked"`
	UpstreamHasAuth    bool   `json:"upstream_has_auth"`
	EffectiveSource    string `json:"effective_source"`
	EffectiveSummary   string `json:"effective_summary"`
	EnvConfigured      bool   `json:"env_configured"`
	EnvSummary         string `json:"env_summary"`
	Revision           int64  `json:"revision"`
	UpdatedBy          string `json:"updated_by"`
	UpdatedAt          string `json:"updated_at"`
	SidecarSynced      bool   `json:"sidecar_synced"`
	AnisetteEnvOnly    bool   `json:"anisette_env_only"`
}

type systemDefaultProxyUpdateRequest struct {
	Enabled       bool   `json:"enabled"`
	Endpoint      string `json:"endpoint"`
	Upstream      string `json:"upstream"`
	ClearUpstream bool   `json:"clear_upstream"`
	ClearAll      bool   `json:"clear_all"`
}

type systemDefaultProxyTestRequest struct {
	Enabled             bool   `json:"enabled"`
	Endpoint            string `json:"endpoint"`
	Upstream            string `json:"upstream"`
	ClearUpstream       bool   `json:"clear_upstream"`
	UseCurrentEffective bool   `json:"use_current_effective"`
}

func maskProxyField(raw string) (masked string, hasAuth bool) {
	masked = netproxy.MaskProxyEndpoint(raw)
	hasAuth = strings.Contains(masked, "://***@")
	return masked, hasAuth
}

func (s *Server) buildSystemDefaultProxyDTO(ctx context.Context) systemDefaultProxyDTO {
	state := netproxy.DefaultEgressInfo()
	dto := systemDefaultProxyDTO{
		EffectiveSource:  state.Source,
		EffectiveSummary: netproxy.DefaultEgressSummary(state.Config),
		EnvConfigured:    strings.TrimSpace(state.EnvConfig.Endpoint) != "",
		EnvSummary:       netproxy.DefaultEgressSummary(state.EnvConfig),
		SidecarSynced:    true,
		AnisetteEnvOnly:  strings.TrimSpace(os.Getenv("ICLOUD_API_ANISETTE_SERVERS")) != "",
	}
	if s == nil {
		return dto
	}
	dpStore := s.defaultProxyStore()
	if dpStore == nil {
		return dto
	}
	stored, err := dpStore.GetSystemDefaultProxyConfig(ctx)
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("读取全局默认兜底代理配置失败", "error", err)
		}
		return dto
	}
	dto.Enabled = stored.Enabled
	dto.Configured = stored.EndpointCiphertext != ""
	dto.UpstreamConfigured = stored.UpstreamCiphertext != ""
	dto.Revision = stored.Revision
	dto.UpdatedBy = stored.UpdatedBy
	dto.UpdatedAt = adminAPITime(stored.UpdatedAt)
	if s.cipher != nil && stored.EndpointCiphertext != "" {
		if ep, decErr := s.cipher.DecryptSystemProxyValue("endpoint", stored.EndpointCiphertext); decErr == nil {
			dto.EndpointMasked, dto.EndpointHasAuth = maskProxyField(ep)
		} else {
			dto.EndpointMasked = "(unavailable)"
		}
	}
	if s.cipher != nil && stored.UpstreamCiphertext != "" {
		if up, decErr := s.cipher.DecryptSystemProxyValue("upstream", stored.UpstreamCiphertext); decErr == nil {
			dto.UpstreamMasked, dto.UpstreamHasAuth = maskProxyField(up)
		} else {
			dto.UpstreamMasked = "(unavailable)"
		}
	}
	return dto
}

func (s *Server) adminSystemGetDefaultProxy(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !s.adminSystemPermission(c, false) {
		return
	}
	writeAdminAPIData(c, http.StatusOK, s.buildSystemDefaultProxyDTO(c.Request.Context()))
}

func (s *Server) adminSystemUpdateDefaultProxy(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !s.adminSystemPermission(c, true) {
		return
	}
	var input systemDefaultProxyUpdateRequest
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	admin := mustSession(c)
	dpStore := s.defaultProxyStore()
	if dpStore == nil || s.cipher == nil {
		writeAdminAPIError(c, http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "系统配置存储尚未就绪")
		return
	}
	ctx := c.Request.Context()
	if input.ClearAll {
		saved, err := dpStore.SaveSystemDefaultProxyConfig(ctx, domain.SystemDefaultProxyConfig{
			Enabled:   false,
			UpdatedBy: admin.Username,
		})
		if err != nil {
			if s.store != nil {
				s.audit(c, &admin.AdminID, admin.Username, "system_default_proxy_update", "system", "default_proxy", "failed", "clear_error")
			}
			s.writeAdminAPIInternalError(c, err)
			return
		}
		netproxy.SetAdminDefaultEgress(netproxy.Config{})
		s.evictDefaultEgressRuntime(ctx)
		if s.store != nil {
			s.audit(c, &admin.AdminID, admin.Username, "system_default_proxy_update", "system", "default_proxy", "success",
				fmt.Sprintf("clear_all=true revision=%d source=%s", saved.Revision, netproxy.DefaultEgressInfo().Source))
		}
		writeAdminAPIData(c, http.StatusOK, s.buildSystemDefaultProxyDTO(ctx))
		return
	}
	if input.ClearUpstream && strings.TrimSpace(input.Upstream) != "" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "清除前置代理时请留空前置代理输入")
		return
	}
	existing, err := dpStore.GetSystemDefaultProxyConfig(ctx)
	if err != nil {
		if s.store != nil {
			s.audit(c, &admin.AdminID, admin.Username, "system_default_proxy_update", "system", "default_proxy", "failed", "load_error")
		}
		s.writeAdminAPIInternalError(c, err)
		return
	}
	next := domain.SystemDefaultProxyConfig{
		Enabled:            input.Enabled,
		EndpointCiphertext: existing.EndpointCiphertext,
		UpstreamCiphertext: existing.UpstreamCiphertext,
		UpdatedBy:          admin.Username,
	}
	policy := netproxy.DefaultPolicy()
	if endpoint := strings.TrimSpace(input.Endpoint); endpoint != "" {
		if _, err := netproxy.Parse(endpoint); err != nil {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "落地代理地址或端口格式有误")
			return
		}
		if err := policy.CheckEndpoint(endpoint); err != nil {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", proxyBlockedMessage("落地代理"))
			return
		}
		ct, err := s.cipher.EncryptSystemProxyValue("endpoint", endpoint)
		if err != nil {
			s.writeAdminAPIInternalError(c, err)
			return
		}
		next.EndpointCiphertext = ct
	}
	if input.ClearUpstream {
		next.UpstreamCiphertext = ""
	} else if upstream := strings.TrimSpace(input.Upstream); upstream != "" {
		if _, err := netproxy.Parse(upstream); err != nil {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "前置代理地址或端口格式有误")
			return
		}
		if err := policy.CheckEndpoint(upstream); err != nil {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", proxyBlockedMessage("前置代理"))
			return
		}
		ct, err := s.cipher.EncryptSystemProxyValue("upstream", upstream)
		if err != nil {
			s.writeAdminAPIInternalError(c, err)
			return
		}
		next.UpstreamCiphertext = ct
	}
	if next.Enabled && next.EndpointCiphertext == "" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "开启全局默认代理后请填写落地代理地址")
		return
	}
	var activeCfg netproxy.Config
	if next.Enabled {
		endpoint, decErr := s.cipher.DecryptSystemProxyValue("endpoint", next.EndpointCiphertext)
		if decErr != nil {
			s.writeAdminAPIInternalError(c, decErr)
			return
		}
		upstream := ""
		if next.UpstreamCiphertext != "" {
			upstream, decErr = s.cipher.DecryptSystemProxyValue("upstream", next.UpstreamCiphertext)
			if decErr != nil {
				s.writeAdminAPIInternalError(c, decErr)
				return
			}
		}
		validated, valErr := netproxy.ParseDefaultEgress(endpoint, upstream, policy)
		if valErr != nil {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "代理配置校验失败，请检查地址格式与网络策略")
			return
		}
		activeCfg = validated
	}
	saved, err := dpStore.SaveSystemDefaultProxyConfig(ctx, next)
	if err != nil {
		if s.store != nil {
			s.audit(c, &admin.AdminID, admin.Username, "system_default_proxy_update", "system", "default_proxy", "failed", "save_error")
		}
		s.writeAdminAPIInternalError(c, err)
		return
	}
	if saved.Enabled {
		netproxy.SetAdminDefaultEgress(activeCfg)
	} else {
		netproxy.SetAdminDefaultEgress(netproxy.Config{})
	}
	s.evictDefaultEgressRuntime(ctx)
	if s.store != nil {
		s.audit(c, &admin.AdminID, admin.Username, "system_default_proxy_update", "system", "default_proxy", "success",
			fmt.Sprintf("enabled=%t upstream=%t revision=%d source=%s", saved.Enabled, saved.UpstreamCiphertext != "", saved.Revision, netproxy.DefaultEgressInfo().Source))
	}
	writeAdminAPIData(c, http.StatusOK, s.buildSystemDefaultProxyDTO(ctx))
}

func (s *Server) resolveSystemDefaultProxyCandidate(ctx context.Context, input systemDefaultProxyTestRequest) (netproxy.Config, string, error) {
	if input.ClearUpstream && strings.TrimSpace(input.Upstream) != "" {
		return netproxy.Config{}, "清除前置代理时请留空前置代理输入", nil
	}
	policy := netproxy.DefaultPolicy()
	var existing domain.SystemDefaultProxyConfig
	if dpStore := s.defaultProxyStore(); dpStore != nil {
		loaded, err := dpStore.GetSystemDefaultProxyConfig(ctx)
		if err != nil {
			return netproxy.Config{}, "", err
		}
		existing = loaded
	}

	usedCurrent := false
	endpoint := strings.TrimSpace(input.Endpoint)
	if endpoint != "" {
		if _, err := netproxy.Parse(endpoint); err != nil {
			return netproxy.Config{}, "落地代理地址或端口格式有误", nil
		}
		if err := policy.CheckEndpoint(endpoint); err != nil {
			return netproxy.Config{}, proxyBlockedMessage("落地代理"), nil
		}
	} else if !input.UseCurrentEffective && existing.EndpointCiphertext != "" && s.cipher != nil {
		decrypted, err := s.cipher.DecryptSystemProxyValue("endpoint", existing.EndpointCiphertext)
		if err != nil {
			return netproxy.Config{}, "", err
		}
		endpoint = decrypted
	} else if cur := netproxy.DefaultEgress(); strings.TrimSpace(cur.Endpoint) != "" {
		endpoint = cur.Endpoint
		usedCurrent = true
	}
	if endpoint == "" {
		return netproxy.Config{}, "请先填写或启用全局默认代理后再测试", nil
	}

	upstream := ""
	if !input.ClearUpstream {
		if rawUp := strings.TrimSpace(input.Upstream); rawUp != "" {
			if _, err := netproxy.Parse(rawUp); err != nil {
				return netproxy.Config{}, "前置代理地址或端口格式有误", nil
			}
			if err := policy.CheckEndpoint(rawUp); err != nil {
				return netproxy.Config{}, proxyBlockedMessage("前置代理"), nil
			}
			upstream = rawUp
		} else if !input.UseCurrentEffective && existing.UpstreamCiphertext != "" && s.cipher != nil {
			decrypted, err := s.cipher.DecryptSystemProxyValue("upstream", existing.UpstreamCiphertext)
			if err != nil {
				return netproxy.Config{}, "", err
			}
			upstream = decrypted
		} else if usedCurrent {
			upstream = netproxy.DefaultEgress().Upstream
		}
	}
	cfg, err := netproxy.ParseDefaultEgress(endpoint, upstream, policy)
	if err != nil {
		return netproxy.Config{}, "代理配置校验失败，请检查地址格式与网络策略", nil
	}
	return cfg, "", nil
}

var (
	systemDefaultProxyICloudURL = "https://www.icloud.com/"
	systemDefaultProxyGSAURL    = "https://gsa.apple.com/grandslam/MidService/startMachineProvisioning"
)

func (s *Server) adminSystemTestDefaultProxy(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !s.adminSystemPermission(c, true) {
		return
	}
	var input systemDefaultProxyTestRequest
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	ctx := c.Request.Context()
	proxyCfg, msg, err := s.resolveSystemDefaultProxyCandidate(ctx, input)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	if msg != "" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", msg)
		return
	}
	transport, err := proxyCfg.HTTPTransport()
	if err != nil {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "代理地址格式有误")
		return
	}
	defer transport.CloseIdleConnections()

	icloudCtx, icloudCancel := context.WithTimeout(ctx, 15*time.Second)
	defer icloudCancel()
	req, err := http.NewRequestWithContext(icloudCtx, http.MethodGet, systemDefaultProxyICloudURL, nil)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client := &http.Client{Transport: transport, CheckRedirect: noRedirect}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		message, hop, stage := describeProxyTestFailure(err)
		if s.logger != nil {
			s.logger.Warn("全局默认代理连通检查失败", "hop", hop, "stage", stage, "request_id", requestID(c))
		}
		writeAdminAPIError(c, http.StatusBadGateway, "PROXY_CONNECT_FAILED", message)
		return
	}
	_ = resp.Body.Close()
	icloudDuration := time.Since(start).Milliseconds()

	gsaCfg := proxyCfg
	gsaCfg.TLSConfig = &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    applenative.AppleRootCertPool(),
	}
	gsaRT, gsaErr := gsaCfg.AppleHTTPTransport()
	if gsaErr != nil {
		gsaRT = transport
	} else {
		defer func() {
			if closer, ok := gsaRT.(interface{ CloseIdleConnections() }); ok {
				closer.CloseIdleConnections()
			}
		}()
	}
	gsaCtx, gsaCancel := context.WithTimeout(ctx, 8*time.Second)
	defer gsaCancel()
	gsaReq, reqErr := http.NewRequestWithContext(gsaCtx, http.MethodGet, systemDefaultProxyGSAURL, nil)
	gsaReachable := false
	gsaStatus := 0
	var gsaDuration int64
	gsaErrorMsg := ""
	if reqErr == nil {
		gsaClient := &http.Client{Transport: gsaRT, CheckRedirect: noRedirect}
		gsaStart := time.Now()
		gsaResp, probeErr := gsaClient.Do(gsaReq)
		gsaDuration = time.Since(gsaStart).Milliseconds()
		if probeErr != nil {
			gsaErrorMsg, _, _ = describeProxyTestFailure(probeErr)
		} else {
			gsaReachable = true
			gsaStatus = gsaResp.StatusCode
			_ = gsaResp.Body.Close()
		}
	}

	epMasked, _ := maskProxyField(proxyCfg.Endpoint)
	upMasked, _ := maskProxyField(proxyCfg.Upstream)
	payload := gin.H{
		"ok":                     true,
		"duration_ms":            icloudDuration,
		"status_code":            resp.StatusCode,
		"tested_endpoint_masked": epMasked,
		"tested_upstream_masked": upMasked,
		"gsa_reachable":          gsaReachable,
		"gsa_status_code":        gsaStatus,
		"gsa_duration_ms":        gsaDuration,
	}
	if gsaErrorMsg != "" {
		payload["gsa_error"] = gsaErrorMsg
	}
	if s.familyService != nil {
		probeCtx, probeCancel := context.WithTimeout(ctx, 6*time.Second)
		profile, probeErr := s.familyService.ProbeProxyEgressProfile(probeCtx, domain.Account{}, proxyCfg)
		probeCancel()
		if probeErr != nil {
			if s.logger != nil {
				s.logger.Warn("全局默认代理出口 GeoIP 画像探测失败", "error", probeErr, "request_id", requestID(c))
			}
		} else {
			payload["egress_profile"] = profile
		}
	}
	writeAdminAPIData(c, http.StatusOK, payload)
}
