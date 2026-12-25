package autologincode

import (
	"errors"
	"testing"
	"time"
)

func TestParseResponseRejectsAllZeroCodeAndEnvelopeStatusCode(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		wantErr error
	}{
		{
			name:    "plain_six_zeros",
			body:    "000000",
			wantErr: ErrNoCode,
		},
		{
			name:    "json_code_six_zeros",
			body:    `{"code":"000000"}`,
			wantErr: ErrNoCode,
		},
		{
			name:    "envelope_status_code_with_null_data",
			body:    `{"code":"200001","msg":"waiting","data":null}`,
			wantErr: ErrNoCode,
		},
		{
			name:    "envelope_status_code_with_empty_data",
			body:    `{"code":"100200","msg":"暂无验证码","data":""}`,
			wantErr: ErrNoCode,
		},
		{
			name:    "text_six_zeros_only",
			body:    `您的 Apple 账户验证码为 000000，请勿泄露`,
			wantErr: ErrNoCode,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := parseResponse([]byte(tc.body))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("parseResponse(%q) = (%+v, %v), want err %v", tc.body, res, err, tc.wantErr)
			}
		})
	}
}

func TestParseResponseIgnoresTimestampMicrosecondsAndNoiseNumbers(t *testing.T) {
	t.Run("iso_timestamp_microseconds_not_treated_as_code", func(t *testing.T) {
		body := `{"msg":"Verification code pending at 2026-12-25T12:21:07.482910Z"}`
		if res, err := parseResponse([]byte(body)); !errors.Is(err, ErrNoCode) {
			t.Fatalf("expected ErrNoCode, got (%+v, %v)", res, err)
		}
	})

	t.Run("iso_timestamp_plus_real_code", func(t *testing.T) {
		body := `{"msg":"[2026-12-25T12:21:07.482910Z] 您的 Apple 账户安全码为：739204"}`
		res, err := parseResponse([]byte(body))
		if err != nil || res.Code != "739204" {
			t.Fatalf("got (%+v, %v), want code 739204", res, err)
		}
	})

	t.Run("chinese_noise_order_amount_ignored", func(t *testing.T) {
		body := `{"content":"订单号: 654321 金额 123456.78 您的验证码是 841920，请勿转发"}`
		res, err := parseResponse([]byte(body))
		if err != nil || res.Code != "841920" {
			t.Fatalf("got (%+v, %v), want code 841920", res, err)
		}
	})

	t.Run("chinese_only_order_number_no_code", func(t *testing.T) {
		body := `{"content":"订单号：654321，单号：998877，金额：100000，验证码请等待"}`
		if res, err := parseResponse([]byte(body)); !errors.Is(err, ErrNoCode) {
			t.Fatalf("expected ErrNoCode, got (%+v, %v)", res, err)
		}
	})

	t.Run("chinese_negative_waiting_markers", func(t *testing.T) {
		for _, body := range []string{
			`{"content":"暂未收到验证码 123456"}`,
			`{"content":"排队获取中，无验证码 654321"}`,
		} {
			if res, err := parseResponse([]byte(body)); !errors.Is(err, ErrNoCode) {
				t.Fatalf("parseResponse(%q) = (%+v, %v), want ErrNoCode", body, res, err)
			}
		}
	})

	t.Run("chinese_positive_markers", func(t *testing.T) {
		for _, tc := range []struct {
			body string
			want string
		}{
			{`{"text":"您的 Apple ID 安全代码是 512839"}`, "512839"},
			{`{"text":"动态码：908172，5分钟内有效"}`, "908172"},
			{`{"text":"Apple 账户代码 314159"}`, "314159"},
		} {
			res, err := parseResponse([]byte(tc.body))
			if err != nil || res.Code != tc.want {
				t.Fatalf("parseResponse(%q) = (%+v, %v), want %q", tc.body, res, err, tc.want)
			}
		}
	})
}

func TestParseResponseErrorZeroTreatedAsSuccess(t *testing.T) {
	cases := []string{
		`{"error":0,"data":{"otp":"482915"}}`,
		`{"error":"0","data":{"verification_code":"482915"}}`,
		`{"error":false,"errors":[],"code":"482915"}`,
		`{"error":"","data":"您的验证码为 482915"}`,
		`{"error":null,"data":{"sms_code":482915}}`,
	}
	for _, body := range cases {
		res, err := parseResponse([]byte(body))
		if err != nil || res.Code != "482915" {
			t.Fatalf("parseResponse(%q) = (%+v, %v), want 482915", body, res, err)
		}
	}

	failCases := []string{
		`{"error":1,"code":"482915"}`,
		`{"error":"rate limited","code":"482915"}`,
		`{"errors":["bad token"],"code":"482915"}`,
		`{"success":false,"code":"482915"}`,
	}
	for _, body := range failCases {
		if res, err := parseResponse([]byte(body)); !errors.Is(err, ErrNoCode) {
			t.Fatalf("parseResponse(%q) = (%+v, %v), want ErrNoCode", body, res, err)
		}
	}
}

func TestParseResponseTimestampPrecedenceDeterministic(t *testing.T) {
	topTime := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	nestedTime := time.Date(2026, 12, 25, 9, 55, 0, 0, time.UTC)

	t.Run("top_level_received_at_beats_nested_timestamp_and_nested_received_at", func(t *testing.T) {
		body := `{"received_at":"2026-12-25T10:00:00Z","data":{"otp":"778899","received_at":"2026-12-25T09:55:00Z","timestamp":"2026-12-25T09:50:00Z","time":"2026-12-25T09:49:00Z"}}`
		for i := 0; i < 30; i++ {
			res, err := parseResponse([]byte(body))
			if err != nil || res.Code != "778899" || res.ReceivedAt == nil || !res.ReceivedAt.Equal(topTime) {
				t.Fatalf("iter %d: got (%+v, %v), want stamp %s", i, res, err, topTime)
			}
		}
	})

	t.Run("explicit_nested_beats_generic_nested", func(t *testing.T) {
		body := `{"data":{"otp":"778899","received_at":"2026-12-25T09:55:00Z","timestamp":"2026-12-25T09:50:00Z"}}`
		res, err := parseResponse([]byte(body))
		if err != nil || res.ReceivedAt == nil || !res.ReceivedAt.Equal(nestedTime) {
			t.Fatalf("got (%+v, %v), want stamp %s", res, err, nestedTime)
		}
	})

	t.Run("conflicting_top_level_explicit_stamps_fail", func(t *testing.T) {
		body := `{"received_at":"2026-12-25T10:00:00Z","created_at":"2026-12-25T10:01:00Z","otp":"778899"}`
		if res, err := parseResponse([]byte(body)); !errors.Is(err, ErrInvalidResponse) {
			t.Fatalf("expected ErrInvalidResponse on top-level conflict, got (%+v, %v)", res, err)
		}
	})
}
