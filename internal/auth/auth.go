// Package auth provides desktop OAuth 2.0 (PKCE) and account-bound token management.
package auth

import "context"

// Account identifies a connected Google Drive account.
type Account struct {
	ID           string
	DisplayEmail string
}

// TokenSource supplies valid OAuth access tokens for a bound account.
type TokenSource interface {
	AccessToken(ctx context.Context) (string, error)
}
