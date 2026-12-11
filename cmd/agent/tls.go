package main

import "crypto/tls"

// insecureTLSConfig returns the TLS config used toward the dashboard.
// Verification is on by default; -insecure only exists for self-signed certs.
func insecureTLSConfig(skipVerify bool) *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: skipVerify, //nolint:gosec // opt-in via -insecure flag
	}
}
