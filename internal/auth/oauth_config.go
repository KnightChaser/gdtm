package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
)

const (
	// DriveScope is the full Google Drive scope required for arbitrary folder browsing and file transfers.
	DriveScope = "https://www.googleapis.com/auth/drive"

	defaultAuthURI  = "https://accounts.google.com/o/oauth2/v2/auth"
	defaultTokenURI = "https://oauth2.googleapis.com/token"
)

// ClientConfig holds the user-supplied Google Desktop OAuth 2.0 client configuration.
type ClientConfig struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret,omitempty"`
	AuthURI      string `json:"auth_uri"`
	TokenURI     string `json:"token_uri"`
}

type googleInstalledWrapper struct {
	Installed *ClientConfig `json:"installed"`
}

// ParseClientConfigJSON parses a Google Cloud Desktop OAuth client JSON file.
func ParseClientConfigJSON(raw []byte) (*ClientConfig, error) {
	var wrapped googleInstalledWrapper
	if err := json.Unmarshal(raw, &wrapped); err != nil {
		return nil, fmt.Errorf("parse oauth client json: %w", err)
	}
	if wrapped.Installed == nil {
		return nil, errors.New("oauth client json must contain an 'installed' desktop client object")
	}
	cfg := *wrapped.Installed
	if cfg.ClientID == "" {
		return nil, errors.New("oauth client_id must not be empty")
	}
	if cfg.AuthURI == "" {
		cfg.AuthURI = defaultAuthURI
	}
	if cfg.TokenURI == "" {
		cfg.TokenURI = defaultTokenURI
	}
	return &cfg, nil
}

// PKCE holds a PKCE S256 verifier/challenge pair.
type PKCE struct {
	Verifier  string
	Challenge string
}

// GeneratePKCE creates a cryptographically random PKCE S256 verifier and challenge.
func GeneratePKCE() (PKCE, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return PKCE{}, fmt.Errorf("generate pkce verifier: %w", err)
	}
	verifier := base64.RawURLEncoding.EncodeToString(buf)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	return PKCE{
		Verifier:  verifier,
		Challenge: challenge,
	}, nil
}

// GenerateState creates a cryptographically random OAuth state parameter.
func GenerateState() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate oauth state: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
