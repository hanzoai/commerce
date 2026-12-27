package middleware

import (
	"testing"

	"github.com/valyala/fasthttp"
)

func BenchmarkPinJSONSubjectFields_NoMatch(b *testing.B) {
	body := []byte(`{"amount":4900,"currency":"usd","plan":"pro-monthly","quantity":2,"metadata":{"source":"console","region":"us-west-2","features":["analytics","gpu"]}}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = pinJSONSubjectFields(body, "hanzo")
	}
}

func BenchmarkPinJSONSubjectFields_Match(b *testing.B) {
	body := []byte(`{"customerId":"spoofed","amount":4900,"currency":"usd","plan":"pro-monthly","metadata":{"source":"console","nested":{"a":1,"b":2,"c":"three"}}}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = pinJSONSubjectFields(body, "hanzo")
	}
}

func BenchmarkLockBillingSubject_NoQuery(b *testing.B) {
	var req fasthttp.Request
	req.SetRequestURI("/v1/billing/plans")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		lockBillingSubject(&req, "hanzo")
	}
}

func BenchmarkLockBillingSubject_Match(b *testing.B) {
	var req fasthttp.Request
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req.SetRequestURI("/v1/billing/balance?user=spoofed&currency=usd")
		lockBillingSubject(&req, "hanzo")
	}
}

func BenchmarkConsumeOrgOverride_Absent(b *testing.B) {
	var req fasthttp.Request
	req.SetRequestURI("/v1/billing/balance?user=hanzo&currency=usd")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = consumeOrgOverride(&req)
	}
}
