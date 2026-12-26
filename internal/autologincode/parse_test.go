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

	t.Run("conflicting_same_priority_same_depth_stamps_fail", func(t *testing.T) {
		for _, body := range []string{
			`{"received_at":"2026-12-25T10:00:00Z","received_time":"2026-12-25T10:01:00Z","otp":"778899"}`,
			`{"created_at":"2026-12-25T10:00:00Z","create_time":"2026-12-25T10:01:00Z","otp":"778899"}`,
		} {
			if res, err := parseResponse([]byte(body)); !errors.Is(err, ErrInvalidResponse) {
				t.Fatalf("expected ErrInvalidResponse on same-priority conflict %q, got (%+v, %v)", body, res, err)
			}
		}
	})

	t.Run("same_level_different_priority_stamps_select_highest_priority", func(t *testing.T) {
		receivedAt := time.Date(2026, 12, 25, 10, 0, 5, 0, time.UTC)
		msgTime := time.Date(2026, 12, 25, 10, 0, 4, 0, time.UTC)
		createdAt := time.Date(2026, 12, 25, 10, 0, 3, 0, time.UTC)
		cases := []struct {
			name string
			body string
			want time.Time
		}{
			{
				name: "received_at_beats_sent_at",
				body: `{"received_at":"2026-12-25T10:00:05Z","sent_at":"2026-12-25T10:00:01Z","otp":"778899"}`,
				want: receivedAt,
			},
			{
				name: "received_at_beats_created_at_and_message_time",
				body: `{"received_at":"2026-12-25T10:00:05Z","message_time":"2026-12-25T10:00:04Z","created_at":"2026-12-25T10:00:03Z","otp":"778899"}`,
				want: receivedAt,
			},
			{
				name: "message_time_beats_created_at_and_sent_at",
				body: `{"message_time":"2026-12-25T10:00:04Z","created_at":"2026-12-25T10:00:03Z","sent_at":"2026-12-25T10:00:01Z","otp":"778899"}`,
				want: msgTime,
			},
			{
				name: "created_at_beats_sent_at",
				body: `{"created_at":"2026-12-25T10:00:03Z","sent_at":"2026-12-25T10:00:01Z","otp":"778899"}`,
				want: createdAt,
			},
			{
				name: "same_priority_equal_values_succeed",
				body: `{"received_at":"2026-12-25T10:00:05Z","arrived_at":"2026-12-25T10:00:05Z","otp":"778899"}`,
				want: receivedAt,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				for i := 0; i < 10; i++ {
					res, err := parseResponse([]byte(tc.body))
					if err != nil || res.Code != "778899" || res.ReceivedAt == nil || !res.ReceivedAt.Equal(tc.want) {
						t.Fatalf("iter %d: got (%+v, %v), want stamp %s", i, res, err, tc.want)
					}
				}
			})
		}
	})
}

func TestParseResponseEnvelopeNullDataNegativeWordBoundariesAndPositivePhrases(t *testing.T) {
	t.Run("top_level_string_code_allowed_with_null_or_empty_data_without_negative_msg", func(t *testing.T) {
		for _, body := range []string{
			`{"code":"482910","data":null}`,
			`{"code":"482910","result":""}`,
			`{"code":"482910","msg":"No error","data":null}`,
			`{"code":"482910","msg":"no_error","data":""}`,
			`{"code":"482910","msg":"ok","data":null}`,
			`{"code":"482910","status":"success","data":null}`,
			`{"code":"200000","msg":"您的验证码为 482910","data":null}`,
		} {
			res, err := parseResponse([]byte(body))
			if err != nil || res.Code != "482910" {
				t.Fatalf("parseResponse(%q) = (%+v, %v), want code 482910", body, res, err)
			}
		}
	})

	t.Run("numeric_status_code_and_non_success_envelope_still_rejected", func(t *testing.T) {
		for _, body := range []string{
			`{"code":100001,"data":null}`,
			`{"code":"100404","msg":"record not found","data":null}`,
			`{"code":"100500","detail":"service busy","data":""}`,
			`{"code":"200001","msg":"waiting","data":null}`,
			`{"code":"100200","msg":"暂无验证码","data":""}`,
		} {
			if res, err := parseResponse([]byte(body)); !errors.Is(err, ErrNoCode) {
				t.Fatalf("parseResponse(%q) = (%+v, %v), want ErrNoCode", body, res, err)
			}
		}
	})

	t.Run("negative_marker_word_boundaries_and_benign_phrases", func(t *testing.T) {
		allowCases := []string{
			`{"msg":"No error","code":"482910"}`,
			`{"msg":"0 error","code":"482910"}`,
			`{"msg":"without error","code":"482910"}`,
			`{"code":"482910","message":"error@example.com"}`,
			`{"content":"Awaiting confirmation: your sign-in code is 482910 (unexpired)."}`,
			`{"content":"Your Apple ID code is 482910. If you received this message in error, please ignore it."}`,
		}
		for _, body := range allowCases {
			res, err := parseResponse([]byte(body))
			if err != nil || res.Code != "482910" {
				t.Fatalf("expected allow for %q, got (%+v, %v)", body, res, err)
			}
		}

		rejectCases := []string{
			`{"content":"Verification code invalid 482910"}`,
			`{"content":"Verification code expired 482910"}`,
			`{"content":"Waiting for verification code 482910"}`,
			`{"content":"No code available yet 482910"}`,
			`{"content":"Verification code not received 482910"}`,
			`{"content":"Error loading verification code 482910"}`,
		}
		for _, body := range rejectCases {
			if res, err := parseResponse([]byte(body)); !errors.Is(err, ErrNoCode) {
				t.Fatalf("expected ErrNoCode for %q, got (%+v, %v)", body, res, err)
			}
		}
	})

	t.Run("expanded_positive_code_phrases_and_no_context_reject", func(t *testing.T) {
		positiveCases := []struct {
			body string
			want string
		}{
			{`{"text":"Your sign-in code: 482910"}`, "482910"},
			{`{"text":"Signin code 482910"}`, "482910"},
			{`{"text":"Login code 482910"}`, "482910"},
			{`{"text":"Apple ID: 482910"}`, "482910"},
			{`{"text":"Apple Account: 482910"}`, "482910"},
			{`{"text":"Your Apple ID (123456@icloud.com) verification code is 482910"}`, "482910"},
			{`{"text":"Verification code: 482910 for error@example.com"}`, "482910"},
			{`{"text":"Your code is 482910."}`, "482910"},
			{`{"text":"您的登录代码为 482910"}`, "482910"},
			{`{"text":"您的登入代碼：482910"}`, "482910"},
			{`{"text":"安全代码 482910"}`, "482910"},
			{`{"text":"验证代码 482910"}`, "482910"},
			{`{"text":"代码为 482910"}`, "482910"},
			{`{"text":"代码是 482910"}`, "482910"},
		}
		for _, tc := range positiveCases {
			res, err := parseResponse([]byte(tc.body))
			if err != nil || res.Code != tc.want {
				t.Fatalf("parseResponse(%q) = (%+v, %v), want %q", tc.body, res, err, tc.want)
			}
		}

		// Plain text with 6 digits but no positive code context, or Apple ID/Account emails and
		// non-code references, must still be rejected.
		for _, body := range []string{
			`{"text":"Package 482910 has arrived at pickup station"}`,
			`{"text":"您的快递 482910 已签收"}`,
			`{"text":"Apple ID: 123456@example.com"}`,
			`{"text":"Apple Account: user123456@icloud.com"}`,
			`{"text":"Apple ID support ticket 123456"}`,
		} {
			if res, err := parseResponse([]byte(body)); !errors.Is(err, ErrNoCode) {
				t.Fatalf("expected ErrNoCode without positive context for %q, got (%+v, %v)", body, res, err)
			}
		}
	})
}
