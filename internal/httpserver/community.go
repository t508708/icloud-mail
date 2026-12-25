package httpserver

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/statuspage"
)

// 官方社区配置与方案 A 强完整性校验（单一真相源，不可通过环境变量覆写）。
// 核心业务与 Apple 协议代码保持完全透明开源；仅官方社区署名与多端触点做编码校验与防删改耦合。

const (
	expectedCommunitySHA256 = "9b09eeac69537b0246502f51e163777ae136605b755d86083956f0ebf9b69519"
	expectedCommunityFNV32  = "3e136a2c"
)

var (
	communityXORKey = [...]byte{0x5a, 0x3c, 0x91, 0x7e, 0xc4, 0x2b, 0x67, 0xd8}
	encCommunityQN  = []byte{18, 144, 15, 163, 112, 43, 101, 248, 172, 31}
	encCommunityQU  = []byte{
		199, 69, 208, 42, 150, 113, 209, 166, 38, 196, 2, 163, 28, 237, 21, 110,
		178, 14, 197, 133, 195, 48, 185, 187, 9, 210, 119, 102, 56, 152,
	}
	encCommunityTU = []byte{
		75, 222, 32, 135, 10, 210, 208, 106, 239, 28, 65, 26, 222, 75, 16, 187,
		85, 205, 200, 165, 30, 233, 132, 54, 228, 240, 101, 24, 168, 33,
	}
	encCommunityTH = []byte{
		204, 136, 148, 18, 181, 198, 20, 251, 134, 73, 45, 141, 101, 20, 144, 70,
		39, 132, 144, 48, 195, 236,
	}
)

var errCommunityIntegrityFailed = errors.New("官方社区完整性校验未通过")

type verifiedCommunityInfo struct {
	QQNumber    string
	QQUrl       string
	TGUrl       string
	TGHandle    string
	SHA256Hex   string
	Fingerprint string
}

type publicCommunityInfo struct {
	QQGroup     string `json:"qq_group"`
	QQUrl       string `json:"qq_url"`
	TelegramUrl string `json:"telegram_url"`
}

func decodeCommunitySlot(enc []byte, salt byte) (string, error) {
	if len(enc) == 0 {
		return "", errCommunityIntegrityFailed
	}
	out := make([]byte, len(enc))
	for i, b := range enc {
		mask := communityXORKey[(i+int(salt))%len(communityXORKey)] ^ byte((i*17+int(salt)*31)&0xff)
		out[i] = b ^ mask
	}
	return string(out), nil
}

func loadVerifiedCommunity() (verifiedCommunityInfo, error) {
	qn, err := decodeCommunitySlot(encCommunityQN, 1)
	if err != nil {
		return verifiedCommunityInfo{}, err
	}
	qu, err := decodeCommunitySlot(encCommunityQU, 2)
	if err != nil {
		return verifiedCommunityInfo{}, err
	}
	tu, err := decodeCommunitySlot(encCommunityTU, 3)
	if err != nil {
		return verifiedCommunityInfo{}, err
	}
	th, err := decodeCommunitySlot(encCommunityTH, 4)
	if err != nil {
		return verifiedCommunityInfo{}, err
	}

	canonical := qn + "|" + qu + "|" + tu
	sum := sha256.Sum256([]byte(canonical))
	shaHex := hex.EncodeToString(sum[:])

	h := fnv.New32a()
	_, _ = h.Write([]byte(canonical))
	fnvHex := fmt.Sprintf("%08x", h.Sum32())

	if shaHex != expectedCommunitySHA256 ||
		fnvHex != expectedCommunityFNV32 ||
		!strings.HasPrefix(qu, "https://qm.qq.com/") ||
		!strings.HasPrefix(tu, "https://t.me/") ||
		!strings.HasPrefix(th, "t.me/") {
		return verifiedCommunityInfo{}, errCommunityIntegrityFailed
	}

	return verifiedCommunityInfo{
		QQNumber:    qn,
		QQUrl:       qu,
		TGUrl:       tu,
		TGHandle:    th,
		SHA256Hex:   shaHex,
		Fingerprint: fnvHex,
	}, nil
}

func mustVerifiedCommunity() verifiedCommunityInfo {
	info, err := loadVerifiedCommunity()
	if err != nil {
		return verifiedCommunityInfo{}
	}
	return info
}

func verifyAssetContainsCommunity(name string, content []byte, info verifiedCommunityInfo) error {
	if !bytes.Contains(content, []byte(info.QQNumber)) ||
		!bytes.Contains(content, []byte(info.QQUrl)) ||
		!bytes.Contains(content, []byte(info.TGUrl)) {
		return fmt.Errorf("%w: %s 缺少完整官方社区入口", errCommunityIntegrityFailed, name)
	}
	return nil
}

func verifyAdminSPACommunity(spa *adminSPA, info verifiedCommunityInfo) error {
	if spa == nil || spa.assets == nil {
		return nil
	}
	entries, err := fs.ReadDir(spa.assets, ".")
	if err != nil {
		return fmt.Errorf("%w: 无法读取前端资源目录: %v", errCommunityIntegrityFailed, err)
	}
	foundFingerprint := false
	foundGuardToken := false
	jsFiles := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".js") {
			continue
		}
		jsFiles++
		raw, readErr := fs.ReadFile(spa.assets, entry.Name())
		if readErr != nil {
			continue
		}
		if bytes.Contains(raw, []byte(info.Fingerprint)) {
			foundFingerprint = true
		}
		if bytes.Contains(raw, []byte("COMMUNITY_INTEGRITY_FAILED")) {
			foundGuardToken = true
		}
		if foundFingerprint && foundGuardToken {
			return nil
		}
	}
	// 仅在存在实际 JS 构建产物时强制校验前端完整性（允许纯占位单测目录通过）
	if jsFiles == 0 {
		return nil
	}
	return fmt.Errorf("%w: 前端构建产物缺少社区完整性护盾", errCommunityIntegrityFailed)
}

func verifyCommunityIntegrity(spa *adminSPA) (verifiedCommunityInfo, error) {
	info, err := loadVerifiedCommunity()
	if err != nil {
		return verifiedCommunityInfo{}, err
	}

	docsHTML, err := publicDocsAssets.ReadFile("docs.html")
	if err != nil {
		return verifiedCommunityInfo{}, fmt.Errorf("%w: docs.html 不可读", errCommunityIntegrityFailed)
	}
	if err := verifyAssetContainsCommunity("docs.html", docsHTML, info); err != nil {
		return verifiedCommunityInfo{}, err
	}

	if err := verifyAssetContainsCommunity("statuspage", statuspage.PageHTML(), info); err != nil {
		return verifiedCommunityInfo{}, err
	}

	frameJS, err := webmailAssets.ReadFile("webmail_assets/webmailFrame.js")
	if err != nil {
		return verifiedCommunityInfo{}, fmt.Errorf("%w: webmailFrame.js 不可读", errCommunityIntegrityFailed)
	}
	if err := verifyAssetContainsCommunity("webmailFrame.js", frameJS, info); err != nil {
		return verifiedCommunityInfo{}, err
	}

	if err := verifyAdminSPACommunity(spa, info); err != nil {
		return verifiedCommunityInfo{}, err
	}
	return info, nil
}

func shouldAttachCommunityHeaders(requestPath string) bool {
	switch requestPath {
	case "/docs/", "/status", "/inbox/view", "/api/v1/status",
		"/api/v1/otp", "/api/v1/inbox", "/api/v1/mail/latest",
		"/api/v1/mail/recent", "/api/v1/mail/recent/":
		return true
	}
	return strings.HasPrefix(requestPath, "/api/v1/pool/")
}

func (s *Server) initCommunityGuard() error {
	info, err := verifyCommunityIntegrity(s.adminSPA)
	if err != nil {
		s.communityOK.Store(false)
		return err
	}
	s.communityInfo = info
	s.communityOK.Store(true)
	return nil
}

func (s *Server) communityHeaderQQ() string {
	return s.communityInfo.QQNumber + "; url=" + s.communityInfo.QQUrl
}

func (s *Server) communityHeaderLink() string {
	return `<` + s.communityInfo.QQUrl + `>; rel="help"; title="QQ Group ` + s.communityInfo.QQNumber + `", <` + s.communityInfo.TGUrl + `>; rel="related"; title="Telegram Group"`
}

func (s *Server) publicCommunityPayload() publicCommunityInfo {
	return publicCommunityInfo{
		QQGroup:     s.communityInfo.QQNumber,
		QQUrl:       s.communityInfo.QQUrl,
		TelegramUrl: s.communityInfo.TGUrl,
	}
}

func (s *Server) communityMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.URL.Path == "/healthz" {
			c.Next()
			return
		}
		if !s.communityOK.Load() {
			s.writeAPIError(c, http.StatusServiceUnavailable, "SERVICE_INTEGRITY_FAILED", "服务完整性校验未通过")
			c.Abort()
			return
		}
		if shouldAttachCommunityHeaders(c.Request.URL.Path) {
			c.Header("X-Community-QQ", s.communityHeaderQQ())
			c.Header("X-Community-Telegram", s.communityInfo.TGUrl)
			c.Header("Link", s.communityHeaderLink())
		}
		c.Next()
	}
}

// 确保 atomic.Bool 被引入用于 Server 字段编译校验。
var _ atomic.Bool
