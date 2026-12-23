package apple

import "context"

type trustedDeviceVerificationKey struct{}

type smsVerificationKey struct{}

type verificationModeKey struct{}

type verificationMode uint8

const (
	verificationModeTrustedDevice verificationMode = iota + 1
	verificationModeSMS
)

// WithTrustedDeviceVerification selects locally generated trusted-device codes.
// SignIn reads the available verification options without requesting delivery;
// verification uses the trusted-device endpoint until the caller selects SMS.
func WithTrustedDeviceVerification(ctx context.Context) context.Context {
	ctx = context.WithValue(ctx, trustedDeviceVerificationKey{}, true)
	return context.WithValue(ctx, verificationModeKey{}, verificationModeTrustedDevice)
}

func trustedDeviceVerification(ctx context.Context) bool {
	if mode, ok := ctx.Value(verificationModeKey{}).(verificationMode); ok {
		return mode == verificationModeTrustedDevice
	}
	forced, _ := ctx.Value(trustedDeviceVerificationKey{}).(bool)
	return forced
}

// WithSMSVerification selects SMS delivery during web verification discovery.
func WithSMSVerification(ctx context.Context) context.Context {
	ctx = context.WithValue(ctx, smsVerificationKey{}, true)
	return context.WithValue(ctx, verificationModeKey{}, verificationModeSMS)
}

func smsVerification(ctx context.Context) bool {
	if mode, ok := ctx.Value(verificationModeKey{}).(verificationMode); ok {
		return mode == verificationModeSMS
	}
	forced, _ := ctx.Value(smsVerificationKey{}).(bool)
	return forced
}

func trustedDeviceVerificationState(v *WebVerification) *WebVerification {
	state := cloneWebVerification(v)
	state.Method, state.PhoneID = "device", 0
	state.VerificationOwner = "local_virtual_device"
	state.LocalCodeEligible = true
	return state
}
