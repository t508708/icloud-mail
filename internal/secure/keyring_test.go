package secure

import (
	"encoding/base64"
	"testing"
)

func TestInspectCheckpointProxyAndPoolEnvelopes(t *testing.T) {
	payload := base64.RawURLEncoding.EncodeToString(make([]byte, 28))
	for _, version := range []string{"anp1", "spc2", "pck2"} {
		t.Run(version, func(t *testing.T) {
			for _, keyed := range []bool{false, true} {
				prefix, keyID := version+".", PrimaryKeyID
				if keyed {
					prefix, keyID = prefix+"k2.", "k2"
				}
				info, err := InspectCiphertextEnvelope(prefix + payload)
				if err != nil || info.Version != version || info.LegacyVersion != (version == "anp1") ||
					info.Keyed != keyed || info.KeyID != keyID {
					t.Fatalf("keyed=%v info=%+v err=%v", keyed, info, err)
				}
				if _, err := InspectCiphertextEnvelope(prefix + "AA"); err == nil {
					t.Fatal("accepted truncated payload")
				}
			}
		})
	}
}
