package auth

import "os"

// Issuer is the one IAM this deployment signs people in with: IAM_ISSUER, which
// its host hands it, else Hanzo's own.
func Issuer() string {
	if v := os.Getenv("IAM_ISSUER"); v != "" {
		return v
	}
	return "https://hanzo.ai"
}
