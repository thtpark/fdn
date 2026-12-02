package domain

import "testing"

func TestFormatMicroCreditsAndTokenCreditEstimation(t *testing.T) {
	cases := []struct {
		micro int64
		want  string
	}{
		{0, "0"},
		{1_000_000, "1"},
		{1_500_000, "1.5"},
		{42_500, "0.0425"},
		{5, "0.000005"},
	}
	for _, tc := range cases {
		if got := FormatMicroCredits(tc.micro); got != tc.want {
			t.Fatalf("FormatMicroCredits(%d) = %q, want %q", tc.micro, got, tc.want)
		}
	}

	if got := EstimateTokenMicroCredits("local", "qwen3.8:27b-q8_0", 50_000, 0, 0, 10_000, 0); got != 0 {
		t.Fatalf("local provider must estimate 0 micro-credits, got %d", got)
	}
	if got := EstimateTokenMicroCredits("codex", "gpt-5.3-codex", 10_000, 8_000, 0, 1_000, 500); got != 390_000 {
		// uncached=2000*50=100k, cached=8000*5=40k, out=1000*250=250k => 390k
		t.Fatalf("unexpected standard-tier micro-credits: %d", got)
	}

	start, err := ParseUsageDateBound("2026-12-01", false)
	end, err2 := ParseUsageDateBound("2026-12-01", true)
	if err != nil || err2 != nil || end-start != 86399 {
		t.Fatalf("unexpected day bounds: start=%d end=%d err=%v/%v", start, end, err, err2)
	}
}
