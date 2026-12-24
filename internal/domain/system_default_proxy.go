package domain

import "time"

// SystemDefaultProxyConfig stores the encrypted singleton fallback proxy
// configured via the admin dashboard.
type SystemDefaultProxyConfig struct {
	Enabled            bool
	EndpointCiphertext string
	UpstreamCiphertext string
	Revision           int64
	UpdatedBy          string
	UpdatedAt          time.Time
}
