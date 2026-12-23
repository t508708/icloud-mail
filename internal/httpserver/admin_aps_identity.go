package httpserver

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/applefamily"
)

func (s *Server) adminPreviewAPSDevice(c *gin.Context) {
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	var input struct {
		PresetID string `json:"preset_id"`
	}
	if c.Request.ContentLength != 0 && !decodeAdminAPIJSON(c, &input) {
		return
	}
	result, err := s.familyService.PreviewDeviceIdentity(c.Request.Context(), id, input.PresetID)
	if err != nil {
		s.writeAPSError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, result)
}

func (s *Server) adminReplaceAPSDevice(c *gin.Context) {
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	var input applefamily.DeviceIdentityInput
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	result, err := s.familyService.ReplaceDeviceIdentity(c.Request.Context(), id, mustSession(c).AdminID, input)
	s.writeAuditedAPSStatus(c, id, "apple_aps_device_identity", result, err)
}
