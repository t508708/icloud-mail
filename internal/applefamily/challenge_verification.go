package applefamily

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"icloud-api/internal/applenative"
	"icloud-api/internal/store"
)

func (s *Service) localCodeEligible(ctx context.Context, accountID int64) bool {
	eligible, _ := s.LocalDeviceCodeEligible(ctx, accountID)
	return eligible
}

// LocalDeviceCodeEligible matches the automatic 2FA selection without taking
// account locks or generating a code.
func (s *Service) LocalDeviceCodeEligible(ctx context.Context, accountID int64) (bool, error) {
	device, err := s.repo.GetAppleAPSDevice(ctx, accountID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return device.Enabled && device.DeviceRegistered && device.CertNotAfter.After(s.now()), nil
}

// UpdateChallengeVerification publishes public delivery choices while preserving
// the challenge's account, generation, lease and session revision.
func (s *Service) UpdateChallengeVerification(ctx context.Context, id string, adminID int64, result NativeAuthResult) error {
	repo, ok := s.repo.(interface {
		GetAuthChallenge(context.Context, string) (store.AuthChallenge, error)
		UpdateAuthChallengeVerification(context.Context, store.AuthChallenge, string, string) error
	})
	if !ok {
		return nil
	}
	row, err := repo.GetAuthChallenge(ctx, id)
	if err != nil {
		return err
	}
	if row.Status != "pending" || row.InitiatorAdminID != adminID {
		return ErrChallengeExpired
	}
	var summary challengeSummary
	if err := json.Unmarshal([]byte(row.SummaryJSON), &summary); err != nil {
		return err
	}
	// Retain only public fields; never persist sessions or upstream credentials.
	public := NativeAuthResult{
		Method: result.Method, SelectedPhoneID: result.SelectedPhoneID,
		TrustedPhones: publicChallengePhones(result.TrustedPhones), RequestAfter: result.RequestAfter,
		VerificationOwner: result.VerificationOwner, LocalCodeEligible: result.LocalCodeEligible,
		TrustedDeviceCount: result.TrustedDeviceCount, TrustedDeviceNames: result.TrustedDeviceNames,
		NoTrustedDevices: result.NoTrustedDevices, PhoneDiscoveryDegraded: result.PhoneDiscoveryDegraded,
	}
	if public.TrustedPhones == nil {
		public.TrustedPhones = []applenative.TrustedPhone{}
	}
	if public.TrustedDeviceNames == nil {
		public.TrustedDeviceNames = []string{}
	}
	summary.Verification = &public
	summary.Method = public.Method
	encoded, err := json.Marshal(summary)
	if err != nil {
		return err
	}
	channel := public.Method
	if channel == "" {
		channel = "unselected"
	}
	if err := repo.UpdateAuthChallengeVerification(ctx, row, string(encoded), channel); errors.Is(err, store.ErrNotFound) {
		return ErrChallengeExpired
	} else {
		return err
	}
}

func publicChallengePhones(phones []applenative.TrustedPhone) []applenative.TrustedPhone {
	public := make([]applenative.TrustedPhone, 0, len(phones))
	for _, phone := range phones {
		if phone.ID <= 0 {
			continue
		}
		tail := strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, phone.LastTwoDigits)
		if len(tail) > 2 {
			tail = tail[len(tail)-2:]
		}
		masked := func(value string) bool {
			digits := 0
			for _, r := range value {
				if r >= '0' && r <= '9' {
					digits++
				}
			}
			return digits <= 4 && strings.ContainsAny(value, "*•xX")
		}
		number := phone.Number
		if !masked(number) {
			number = "******" + tail
		}
		label := phone.Label
		digits := 0
		for _, r := range label {
			if r >= '0' && r <= '9' {
				digits++
			}
		}
		if digits > 4 || len(label) > 128 || label == "" {
			label = number
		}
		public = append(public, applenative.TrustedPhone{ID: phone.ID, LastTwoDigits: tail, Number: number, Label: label})
	}
	return public
}
