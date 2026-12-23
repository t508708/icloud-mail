package domain

import "time"

const (
	AutoLoginChannelAppleAccount          = "apple_account"
	AutoLoginChannelICloudWeb             = "icloud_web"
	AutoLoginCodeSourceURL                = "external_url"
	AutoLoginCodeSourceTrustedDeviceLocal = "trusted_device_local"
	AutoLoginFallbackMethodAuto           = "auto"
	AutoLoginFallbackMethodTrustedDevice  = "trusted_device"
	AutoLoginFallbackMethodSMS            = "sms"
	AutoLoginWebChannelPolicyOnDemand     = "on_demand"
)

func NormalizeAutoLoginCodeSource(source string) string {
	switch source {
	case "", "url", AutoLoginCodeSourceURL:
		return AutoLoginCodeSourceURL
	case AutoLoginCodeSourceTrustedDeviceLocal:
		return source
	default:
		return ""
	}
}

// AccountAutoLoginConfig is private service configuration. CredentialsCiphertext
// is an opaque encrypted envelope, never a public account response field.
type AccountAutoLoginConfig struct {
	AccountID             int64     `json:"-"`
	Enabled               bool      `json:"-"`
	Region                string    `json:"-"`
	CodeSource            string    `json:"-"`
	CredentialsCiphertext string    `json:"-"`
	Revision              int64     `json:"-"`
	CreatedAt             time.Time `json:"-"`
	UpdatedAt             time.Time `json:"-"`
}

// AccountAutoLoginState tracks independent channel backoff across restarts.
type AccountAutoLoginState struct {
	AccountID      int64      `json:"-"`
	Channel        string     `json:"-"`
	ConfigRevision int64      `json:"-"`
	Status         string     `json:"-"`
	Failures       int        `json:"-"`
	LastErrorCode  string     `json:"-"`
	LastAttemptAt  *time.Time `json:"-"`
	LastSuccessAt  *time.Time `json:"-"`
	NextAttemptAt  *time.Time `json:"-"`
	DemandedAt     *time.Time `json:"-"`
}
