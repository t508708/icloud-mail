package applenative

// NativeSessionRecoveryError preserves an explicit upstream authentication
// rejection when the subsequent renewal fails for a different reason.
type NativeSessionRecoveryError struct{ Cause error }

func (e *NativeSessionRecoveryError) Error() string {
	return "native session renewal failed after authentication rejection"
}
func (e *NativeSessionRecoveryError) Unwrap() error        { return e.Cause }
func (e *NativeSessionRecoveryError) Is(target error) bool { return target == ErrNativeSessionExpired }
