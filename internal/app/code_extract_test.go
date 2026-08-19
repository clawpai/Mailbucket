package app

import "testing"

func TestVerificationCodeExtractionAvoidsFalsePositives(t *testing.T) {
	cases := []struct {
		name    string
		subject string
		body    string
		want    string
	}{
		{"english label", "Your verification code", "Use code: 493821 to continue.", "493821"},
		{"chinese label", "登录验证码", "验证码为 834271，10 分钟内有效。", "834271"},
		{"one time password", "Confirm your account", "Your one-time password is: Q7M4K2", "Q7M4K2"},
		{"no labeled code", "Order 20260819", "Your reference number is 12345678.", ""},
		{"random uppercase word", "Welcome ABCD", "Please read the instructions.", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := extractCode(tc.subject, tc.body)
			gotText := ""
			if got != nil {
				gotText = got.(string)
			}
			if gotText != tc.want {
				t.Fatalf("extractCode(%q, %q)=%#v want %#v", tc.subject, tc.body, got, tc.want)
			}
		})
	}
}
