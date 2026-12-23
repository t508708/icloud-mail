package domain

import (
	"crypto/sha256"
	"encoding/hex"
)

const NativeIMAPDeniedDigestKey = "nativeIMAPATokenDeniedDigest"

// Credential identity excludes encryption nonces, timestamps and service URLs.
func NativeMailCredentialDigest(login string, secrets NativeSessionSecrets) string {
	h := sha256.New()
	for _, value := range []string{NormalizeEmail(login), secrets.DSID, secrets.ADSID, secrets.MMEAuthToken,
		secrets.ServiceDataURLs["mailAuthToken"], secrets.ServiceDataURLs["mailMMEAuthToken"]} {
		body := []byte(value)
		_, _ = h.Write(body)
		_, _ = h.Write([]byte{0})
		clear(body)
	}
	return hex.EncodeToString(h.Sum(nil))
}
