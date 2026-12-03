package Dao

import "testing"

func TestExtractRedirectURLReturnsExternalFormAction(t *testing.T) {
	want := "https://openapi.alipay.com/gateway.do?app_id=123&biz_content=%7B%22total_amount%22%3A%2230.00%22%7D"
	html := `<form id="externalForm" name="externalForm" action="https://openapi.alipay.com/gateway.do?app_id=123&amp;biz_content=%7B%22total_amount%22%3A%2230.00%22%7D" method="GET"></form>`

	got, err := ExtractRedirectURL(html)
	if err != nil {
		t.Fatalf("ExtractRedirectURL returned error: %v", err)
	}
	if got != want {
		t.Fatalf("ExtractRedirectURL() = %q, want %q", got, want)
	}
}

func TestExtractRedirectURLKeepsSmart2PayRelativeAction(t *testing.T) {
	want := "AlipayPlus/Payment?token=abc"
	html := `<form action="AlipayPlus/Payment?token=abc"></form>`

	got, err := ExtractRedirectURL(html)
	if err != nil {
		t.Fatalf("ExtractRedirectURL returned error: %v", err)
	}
	if got != want {
		t.Fatalf("ExtractRedirectURL() = %q, want %q", got, want)
	}
}

func TestParsePriceString(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  float64
	}{
		{name: "euro suffix", input: "499€", want: 499},
		{name: "european decimal comma", input: "12,54€", want: 12.54},
		{name: "currency prefix", input: "€ 12.54", want: 12.54},
		{name: "thousands and decimal separators", input: "¥ 1,234.56", want: 1234.56},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parsePriceString(tt.input)
			if err != nil {
				t.Fatalf("parsePriceString(%q): %v", tt.input, err)
			}
			if got != tt.want {
				t.Fatalf("parsePriceString(%q) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}
