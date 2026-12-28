package domain

import (
	"encoding/json"
	"time"
)

const LockedAccountMessage = "该 Apple ID 已被封禁或永久锁定，后台会话已全部失效"

func LockedHMEConnection(id int64) HMEConnectionInfo {
	info := HMEConnectionInfo{AccountID: id, State: "locked", RequiredAction: &HMEConnectionAction{Code: "account_locked", Message: LockedAccountMessage}}
	info.Channels.AppleNative.Status = "locked"
	info.Channels.AppleAccount.Status = "locked"
	info.Channels.ICloudWeb.Status = "locked"
	return info
}

func (info HMEConnectionInfo) MarshalJSON() ([]byte, error) {
	type plain HMEConnectionInfo
	if info.State != "locked" {
		return json.Marshal(plain(info))
	}
	return json.Marshal(struct {
		plain
		Operations struct{} `json:"operations"`
	}{plain: plain(info)})
}

type HMEConnectionIntent = string

const (
	HMEIntentConnect = "connect"
	HMEIntentSync    = "sync"
	HMEIntentCreate  = "create"
	HMEIntentManage  = "manage"
	HMEIntentWebmail = "webmail"
)

// HMEConnectionInfo contains only local connection metadata.
type HMEConnectionInfo struct {
	AccountID          int64                   `json:"account_id"`
	State              string                  `json:"state"`
	ResolvedRegion     string                  `json:"resolved_region"`
	LocalDeviceReady   bool                    `json:"local_device_ready"`
	AutoConnectCapable bool                    `json:"auto_connect_capable"`
	NextRetryAt        *time.Time              `json:"next_retry_at,omitempty"`
	Operations         HMEConnectionOperations `json:"operations"`
	Channels           HMEConnectionChannels   `json:"channels"`
	RequiredAction     *HMEConnectionAction    `json:"required_action,omitempty"`
}

type HMEConnectionOperations struct {
	Sync    bool `json:"sync"`
	Create  bool `json:"create"`
	Manage  bool `json:"manage"`
	Webmail bool `json:"webmail"`
}

type HMEConnectionChannels struct {
	AppleNative  HMEAppleNativeConnection  `json:"apple_native"`
	AppleAccount HMEAppleAccountConnection `json:"apple_account"`
	ICloudWeb    HMEICloudWebConnection    `json:"icloud_web"`
}

type HMEAppleNativeConnection struct {
	Status string `json:"status"`
}

type HMEAppleAccountConnection struct {
	Status          string     `json:"status"`
	Region          string     `json:"region"`
	Health          string     `json:"health"`
	LastRefreshedAt *time.Time `json:"last_refreshed_at"`
	NextRefreshAt   *time.Time `json:"next_refresh_at"`
}

type HMEICloudWebConnection struct {
	Status          string     `json:"status"`
	Region          string     `json:"region"`
	AuthenticatedAt *time.Time `json:"authenticated_at"`
}

type HMEConnectionAction struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func ValidHMEConnectionIntent(intent HMEConnectionIntent) bool {
	switch intent {
	case HMEIntentConnect, HMEIntentSync, HMEIntentCreate, HMEIntentManage, HMEIntentWebmail:
		return true
	}
	return false
}

func (info HMEConnectionInfo) Satisfies(intent HMEConnectionIntent) bool {
	switch intent {
	case HMEIntentConnect:
		return info.State == "ready" && info.RequiredAction == nil && (info.Channels.AppleNative.Status == "authenticated" || info.Channels.AppleAccount.Status == "authenticated" && info.Channels.ICloudWeb.Status == "authenticated")
	case HMEIntentSync:
		return info.Operations.Sync
	case HMEIntentCreate:
		return info.Operations.Create
	case HMEIntentManage:
		return info.Operations.Manage
	case HMEIntentWebmail:
		return info.Operations.Webmail
	}
	return false
}
