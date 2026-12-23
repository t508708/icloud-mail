package secure

import (
	"encoding/base64"
	"errors"
	"strconv"
)

// DeviceGenerationMaxBytes permits the sidecar's complete snapshot JSON envelope.
const DeviceGenerationMaxBytes = 4 << 20

var errDeviceGeneration = errors.New("invalid device generation material")

func deviceGenerationAAD(accountID, generation int64) string {
	return "icloud-api/device-generation/v1/" + strconv.FormatInt(accountID, 10) + "/" + strconv.FormatInt(generation, 10)
}

func (c *Cipher) EncryptDeviceGeneration(accountID, generation int64, plaintext []byte, loginID ...string) (string, error) {
	if !c.ready() || accountID < 1 || generation < 1 || len(plaintext) == 0 || len(plaintext) > DeviceGenerationMaxBytes {
		return "", errDeviceGeneration
	}
	value, err := c.encryptAppleIdentity("dg1", "dg2", deviceGenerationAAD(accountID, generation), "device-generation", accountID, plaintext, loginID, strconv.FormatInt(generation, 10))
	if err != nil {
		return "", errDeviceGeneration
	}
	return value, nil
}

func (c *Cipher) DecryptDeviceGeneration(accountID, generation int64, ciphertext string, loginID ...string) ([]byte, error) {
	active := c.activeAEAD()
	if active == nil || accountID < 1 || generation < 1 {
		return nil, errDeviceGeneration
	}
	maxPayload := DeviceGenerationMaxBytes + active.NonceSize() + active.Overhead()
	if len(ciphertext) > len("dg1.")+maxKeyIDBytes+1+base64.RawURLEncoding.EncodedLen(maxPayload) {
		return nil, errDeviceGeneration
	}
	value, err := c.decryptAppleIdentity("dg1", "dg2", deviceGenerationAAD(accountID, generation), "device-generation", accountID, ciphertext, loginID, strconv.FormatInt(generation, 10))
	if err != nil || len(value) == 0 || len(value) > DeviceGenerationMaxBytes {
		clear(value)
		return nil, errDeviceGeneration
	}
	return value, nil
}
