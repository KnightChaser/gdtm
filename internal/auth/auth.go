// Package auth provides desktop OAuth 2.0 (PKCE) and account-bound token management.
//
// Stub for T01; implementation deferred to T03.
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

// AuthService manages desktop OAuth sign-in, refresh, and disconnect.
type AuthService interface {
	CurrentAccount(ctx context.Context) (*Account, error)
	Disconnect(ctx context.Context) error
}
