package httpserver

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/store"
)

func (s *Server) adminAPISetMailTransport(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	var input struct {
		Transport string `json:"transport"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if !domain.ValidReceiveMode(input.Transport) || input.Transport == "" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "收件模式必须是 none、imap、webmail 或 apple_native")
		return
	}
	if input.Transport == store.MailTransportWebmail && !s.cfg.MailOnDemandOnly {
		writeAdminAPIError(c, http.StatusConflict, "MAIL_ON_DEMAND_REQUIRED", "网页收件需要启用按需取件模式")
		return
	}
	err := s.withAccountLock(c.Request.Context(), id, func() error {
		if input.Transport == domain.ReceiveModeNative {
			account, err := s.store.GetAccount(c.Request.Context(), id)
			if err != nil {
				return err
			}
			row, err := s.store.GetNativeSession(c.Request.Context(), id)
			login := strings.TrimSpace(account.AppleLoginID)
			if login == "" {
				login = account.Email
			}
			if err != nil || row.Status != "authenticated" || !row.HasMMEToken || !strings.EqualFold(row.AppleID, login) {
				return errNativeMailLoginRequired
			}
			device, err := s.store.GetNativeDevice(c.Request.Context(), id)
			if err != nil || device.DeviceCiphertext == "" {
				return errNativeMailLoginRequired
			}
			if _, err := s.cipher.DecryptNativeDevice(id, device.DeviceCiphertext, login); err != nil {
				return errNativeMailLoginRequired
			}
			secrets, err := s.cipher.DecryptNativeSession(id, row.SessionCiphertext, login)
			if err != nil || secrets.DSID == "" || secrets.MMEAuthToken == "" || !strings.EqualFold(secrets.AppleID, login) {
				return errNativeMailLoginRequired
			}
			if secrets.GSAAppSession != nil {
				secrets.GSAAppSession.Clear()
			}
			clear(secrets.GSTokens)
		}
		if input.Transport == store.MailTransportWebmail {
			hme := s.hmeSyncSnapshot()
			if hme == nil {
				return hmesync.ErrLoginRequired
			}
			info, err := hme.GetSession(c.Request.Context(), id)
			if err != nil {
				return err
			}
			if info.Status != hmesync.StatusAuthenticated {
				return hmesync.ErrLoginRequired
			}
		}
		return s.store.SetAccountMailTransport(c.Request.Context(), id, input.Transport)
	})
	if err != nil {
		switch {
		case errors.Is(err, errNativeMailLoginRequired):
			writeAdminAPIError(c, http.StatusConflict, "NATIVE_MAIL_LOGIN_REQUIRED", "请先连接该主号的原生设备会话")
		case errors.Is(err, hmesync.ErrLoginRequired):
			writeAdminAPIError(c, http.StatusConflict, "WEB_MAIL_LOGIN_REQUIRED", "请先登录 iCloud Web 目录连接，再选择网页收件")
		case errors.Is(err, store.ErrAccountDisabled):
			writeAdminAPIError(c, http.StatusConflict, "ACCOUNT_DISABLED", "请先启用主号")
		case errors.Is(err, store.ErrICloudMailboxRequired):
			writeAdminAPIError(c, http.StatusConflict, "ICLOUD_MAILBOX_REQUIRED", "该收件方式适用于直接收件的 iCloud 主号")
		default:
			s.writeAdminAPIStoreReadError(c, err)
		}
		return
	}
	admin := mustSession(c)
	s.audit(c, &admin.AdminID, admin.Username, "set_mail_transport", "account", strconv.FormatInt(id, 10), "success", input.Transport)
	writeAdminAPIData(c, http.StatusOK, gin.H{"transport": input.Transport})
}

var errNativeMailLoginRequired = errors.New("NATIVE_MAIL_LOGIN_REQUIRED")
