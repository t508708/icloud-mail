package httpserver

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

func (s *Server) registerAdminTrustedDevice(protected *gin.RouterGroup) {
	dev := protected.Group("/accounts/:id/apple-device")
	dev.POST("/register", s.adminRegisterTrustedDevice)
	dev.GET("/devices", s.adminListTrustedDevices)
	dev.POST("/devices/remove", s.adminRemoveTrustedDevices)
	dev.DELETE("/devices/:device_id", s.adminRemoveSingleTrustedDevice)
	dev.POST("/code", s.adminGenerateTrustedDeviceCode)
	dev.POST("/circle/approve", s.adminApproveCirclePairing)

	circle := protected.Group("/accounts/:id/apple-native-auth/circle")
	circle.POST("/start", s.adminStartCircleLogin)
	circle.GET("/:circle_id", s.adminGetCircleLoginStatus)
	circle.POST("/pairing", s.adminSubmitCirclePairing)
}

func (s *Server) adminRegisterTrustedDevice(c *gin.Context) {
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	var input struct {
		DeviceName string `json:"device_name"`
	}
	if c.Request.ContentLength != 0 && !decodeAdminAPIJSON(c, &input) {
		return
	}
	result, err := s.familyService.RegisterTrustedDevice(c.Request.Context(), id, input.DeviceName)
	if err != nil {
		s.auditICloudPlus(c, id, "apple_device_register", "failed")
		s.writeAPSError(c, err)
		return
	}
	s.auditICloudPlus(c, id, "apple_device_register", "success")
	writeAdminAPIData(c, http.StatusOK, result)
}

func (s *Server) adminListTrustedDevices(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	result, err := s.familyService.ListTrustedDevices(c.Request.Context(), id)
	if err != nil {
		s.writeAPSError(c, err)
		return
	}
	reuse, err := s.adminDeviceReuse(c, id)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	for i := range result.Devices {
		result.Devices[i].SharedAccountCount = max(1, reuse.DeviceAccounts[result.Devices[i].ID])
	}
	writeAdminAPIData(c, http.StatusOK, result)
}

func (s *Server) adminRemoveTrustedDevices(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	var input struct {
		DeviceIDs          []string `json:"device_ids"`
		AllowRemoveCurrent bool     `json:"allow_remove_current"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	s.executeAdminRemoveTrustedDevices(c, id, input.DeviceIDs, input.AllowRemoveCurrent)
}

func (s *Server) adminRemoveSingleTrustedDevice(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	deviceID := strings.TrimSpace(c.Param("device_id"))
	allowCurrent := c.Query("allow_remove_current") == "true" || c.Query("allow_remove_current") == "1"
	if c.Request.ContentLength > 0 {
		var input struct {
			AllowRemoveCurrent bool `json:"allow_remove_current"`
		}
		if !decodeAdminAPIJSON(c, &input) {
			return
		}
		if input.AllowRemoveCurrent {
			allowCurrent = true
		}
	}
	s.executeAdminRemoveTrustedDevices(c, id, []string{deviceID}, allowCurrent)
}

func (s *Server) executeAdminRemoveTrustedDevices(c *gin.Context, id int64, deviceIDs []string, allowRemoveCurrent bool) {
	result, err := s.familyService.RemoveTrustedDevices(c.Request.Context(), id, deviceIDs, allowRemoveCurrent)
	if err != nil {
		s.auditICloudPlus(c, id, "apple_device_remove", "failed")
		s.writeAPSError(c, err)
		return
	}
	auditStatus := "success"
	if len(result.RemovedIDs) == 0 && len(result.Failed) > 0 {
		auditStatus = "failed"
	}
	s.auditICloudPlus(c, id, "apple_device_remove", auditStatus)
	if reuse, reuseErr := s.adminDeviceReuse(c, id); reuseErr == nil {
		for i := range result.Devices {
			result.Devices[i].SharedAccountCount = max(1, reuse.DeviceAccounts[result.Devices[i].ID])
		}
	} else {
		for i := range result.Devices {
			result.Devices[i].SharedAccountCount = max(1, result.Devices[i].SharedAccountCount)
		}
	}
	writeAdminAPIData(c, http.StatusOK, result)
}

func (s *Server) adminGenerateTrustedDeviceCode(c *gin.Context) {
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	if c.Request.ContentLength != 0 && !decodeAdminAPIJSON(c, &struct{}{}) {
		return
	}
	result, err := s.familyService.GenerateTrustedDeviceCode(c.Request.Context(), id)
	if err != nil {
		s.auditICloudPlus(c, id, "apple_device_code", "failed")
		s.writeAPSError(c, err)
		return
	}
	// Never record the generated 6-digit code in audit logs.
	s.auditICloudPlus(c, id, "apple_device_code", "success")
	c.Header("Cache-Control", "no-store")
	writeAdminAPIData(c, http.StatusOK, result)
}

func (s *Server) adminApproveCirclePairing(c *gin.Context) {
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	var input struct {
		Transaction string `json:"txnid"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	result, err := s.familyService.ApproveCirclePairing(c.Request.Context(), id, mustSession(c).AdminID, input.Transaction)
	if err != nil {
		s.auditICloudPlus(c, id, "apple_circle_approve", "failed")
		s.writeAPSError(c, err)
		return
	}
	s.auditICloudPlus(c, id, "apple_circle_approve", "success")
	c.Header("Cache-Control", "no-store")
	writeAdminAPIData(c, http.StatusOK, result)
}

func (s *Server) adminStartCircleLogin(c *gin.Context) {
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	var input struct {
		ChallengeID string `json:"challenge_id"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	result, err := s.familyService.StartCircleLogin(c.Request.Context(), id, mustSession(c).AdminID, strings.TrimSpace(input.ChallengeID))
	if err != nil {
		s.writeAPSError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusAccepted, result)
}

func (s *Server) adminGetCircleLoginStatus(c *gin.Context) {
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	circleID := strings.TrimSpace(c.Param("circle_id"))
	result, err := s.familyService.GetCircleLoginStatus(c.Request.Context(), id, mustSession(c).AdminID, circleID)
	if err != nil {
		s.writeAPSError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, result)
}

func (s *Server) adminSubmitCirclePairing(c *gin.Context) {
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	var input struct {
		ChallengeID string `json:"challenge_id"`
		CircleID    string `json:"circle_id"`
		PairingCode string `json:"pairing_code"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	result, err := s.familyService.SubmitCirclePairing(c.Request.Context(), id, mustSession(c).AdminID, strings.TrimSpace(input.ChallengeID), strings.TrimSpace(input.CircleID), strings.TrimSpace(input.PairingCode))
	if err != nil {
		s.writeAPSError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, result)
}
