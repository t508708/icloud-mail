package httpserver

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"icloud-api/internal/store"
	"icloud-api/internal/systemupdate"

	"github.com/gin-gonic/gin"
)

var updateMutation sync.Mutex

type systemVersionStatus struct {
	systemupdate.Release
	CurrentVersion   string `json:"current_version"`
	Commit           string `json:"commit"`
	BuildTime        string `json:"build_time"`
	BuildMode        string `json:"build_mode"`
	HasUpdate        bool   `json:"has_update"`
	RemoteURL        string `json:"remote_url"`
	CustomRemoteURL  string `json:"custom_remote_url"`
	DefaultRemoteURL string `json:"default_remote_url"`
	IsDefaultRemote  bool   `json:"is_default_remote"`
	CanConfigure     bool   `json:"can_configure"`
	CanManage        bool   `json:"can_manage"`
	CanSelfUpdate    bool   `json:"can_self_update"`
	NeedRestart      bool   `json:"need_restart"`
	HasRollback      bool   `json:"has_rollback"`
	DockerCommand    string `json:"docker_command"`
}

func (s *Server) versionAccess(c *gin.Context, write, superOnly bool) (*systemVersionStatus, bool) {
	if !s.adminSystemPermission(c, write) {
		return nil, false
	}
	grants, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return nil, false
	}
	admin, err := s.store.GetAdminByID(c.Request.Context(), mustSession(c).AdminID)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return nil, false
	}
	keys := grants.allows(0, adminPermissionManageKeys)
	super := admin.RoleTemplate == "super_admin" && keys
	if admin.Disabled || superOnly && !super {
		s.adminAPIDenyResourcePermission(c, 0, "super_admin")
		return nil, false
	}
	if write && !updateMutation.TryLock() {
		writeAdminAPIError(c, http.StatusConflict, "SYSTEM_UPDATE_BUSY", "系统更新操作进行中，请稍后再试")
		return nil, false
	}
	return &systemVersionStatus{
		CurrentVersion: systemupdate.Version, Commit: systemupdate.Commit,
		BuildTime: systemupdate.BuildTime, BuildMode: systemupdate.BuildMode,
		DefaultRemoteURL: systemupdate.DefaultUpdateRemoteURL,
		CanConfigure:     keys, CanManage: super,
	}, true
}

func (s *Server) checkVersion(c *gin.Context, status *systemVersionStatus, force bool) bool {
	ctx := c.Request.Context()
	cfg, err := s.store.GetSystemUpdateConfig(ctx)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return false
	}
	status.CustomRemoteURL = cfg.RemoteURL
	status.IsDefaultRemote = cfg.RemoteURL == ""
	status.RemoteURL = cfg.RemoteURL
	if status.IsDefaultRemote {
		status.RemoteURL = status.DefaultRemoteURL
	}
	status.Release = systemupdate.Check(ctx, status.RemoteURL, force)
	rawTag := status.LatestVersion
	status.LatestVersion = systemupdate.NormalizeVersion(rawTag)
	if status.CheckStatus == "ok" && status.LatestVersion == "" {
		status.CheckStatus = "error"
		status.CheckMessage = "远端版本号不符合语义版本格式"
	}
	status.HasUpdate = status.CheckStatus == "ok" && systemupdate.IsUpdate(status.LatestVersion)
	if status.BuildMode == "docker" {
		status.DockerCommand = systemupdate.DockerCommand(status.RemoteURL, rawTag)
	}
	status.refreshLocal()
	return true
}

func (status *systemVersionStatus) refreshLocal() {
	if status.BuildMode == "binary" {
		status.NeedRestart = systemupdate.NeedRestart()
		status.HasRollback = systemupdate.HasRollback()
		status.CanSelfUpdate = status.CanManage && status.HasUpdate && systemupdate.CanInstall(status.Release)
	}
}

func (s *Server) adminSystemVersion(c *gin.Context) {
	status, ok := s.versionAccess(c, false, false)
	if !ok {
		return
	}
	force := c.Request.Method == http.MethodPost || c.Query("refresh") == "true"
	if s.checkVersion(c, status, force) {
		writeAdminAPIData(c, http.StatusOK, status)
	}
}

func (s *Server) adminSystemVersionConfig(c *gin.Context) {
	status, ok := s.versionAccess(c, true, false)
	if !ok {
		return
	}
	defer updateMutation.Unlock()
	var input struct {
		RemoteURL *string `json:"remote_url"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if input.RemoteURL == nil {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请提供 remote_url 字段")
		return
	}
	cfg := store.SystemUpdateConfig{RemoteURL: strings.TrimSpace(*input.RemoteURL)}
	if cfg.RemoteURL != "" {
		if err := systemupdate.ValidateRemote(cfg.RemoteURL); err != nil {
			writeAdminAPIError(c, http.StatusBadRequest, "INVALID_UPDATE_REMOTE", err.Error())
			return
		}
	}
	actor := mustSession(c)
	action := "system.version.configure"
	if cfg.RemoteURL == "" {
		action = "system.version.reset"
	}
	if err := s.store.SaveSystemUpdateConfig(c.Request.Context(), cfg, actor.AdminID); err != nil {
		s.audit(c, &actor.AdminID, actor.Username, action, "system", "version", "failed", "")
		s.writeAdminAPIInternalError(c, err)
		return
	}
	systemupdate.Invalidate()
	s.audit(c, &actor.AdminID, actor.Username, action, "system", "version", "success", "")
	if s.checkVersion(c, status, true) {
		writeAdminAPIData(c, http.StatusOK, status)
	}
}

func (s *Server) adminSystemVersionUpdate(c *gin.Context) {
	s.applySystemVersion(c, false)
}

func (s *Server) adminSystemVersionRollback(c *gin.Context) {
	s.applySystemVersion(c, true)
}

func (s *Server) applySystemVersion(c *gin.Context, rollback bool) {
	status, ok := s.versionAccess(c, true, true)
	if !ok {
		return
	}
	defer updateMutation.Unlock()
	var input struct {
		RemoteURL string `json:"remote_url"`
		Version   string `json:"version"`
	}
	if !rollback && status.BuildMode == "binary" && !decodeAdminAPIJSON(c, &input) {
		return
	}
	if !s.checkVersion(c, status, !rollback) {
		return
	}
	if status.BuildMode == "docker" {
		status.CheckMessage = "请在部署主机使用 Docker Compose 切换镜像版本并重建服务"
		writeAdminAPIData(c, http.StatusOK, status)
		return
	}
	actor := mustSession(c)
	action := "system.version.update"
	var err error
	if rollback {
		if !status.HasRollback {
			writeAdminAPIError(c, http.StatusConflict, "NO_ROLLBACK", "没有可用的备份")
			return
		}
		action = "system.version.rollback"
		err = systemupdate.Rollback()
	} else {
		if input.RemoteURL != status.RemoteURL || input.Version != status.LatestVersion || !status.CanSelfUpdate {
			writeAdminAPIError(c, http.StatusConflict, "UPDATE_CHANGED", "请重新检查更新来源、版本和可用安装包")
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Minute)
		defer cancel()
		err = systemupdate.Install(ctx, status.Release)
	}
	if err != nil {
		s.audit(c, &actor.AdminID, actor.Username, action, "system", "version", "failed", "")
		writeAdminAPIError(c, http.StatusBadGateway, "SYSTEM_UPDATE_FAILED", "安装或回滚失败，请检查下载、文件完整性及写入权限")
		return
	}
	s.audit(c, &actor.AdminID, actor.Username, action, "system", "version", "success", input.Version)
	status.refreshLocal()
	writeAdminAPIData(c, http.StatusOK, status)
}
