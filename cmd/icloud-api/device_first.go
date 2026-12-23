package main

import (
	"icloud-api/internal/apple"
	"icloud-api/internal/applefamily"
	"icloud-api/internal/deviceruntime"
	"icloud-api/internal/hmesync"
)

func configureDeviceFirst(hme *hmesync.Service, family *applefamily.Service) {
	deviceruntime.ConfigureDeviceFirst(hme, family)
}

var trustedDeviceVerificationContext = apple.WithTrustedDeviceVerification
