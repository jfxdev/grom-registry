// Package oidc adapts an OpenID Connect provider (for example Pocket ID) to
// the Identity application. It performs discovery lazily, so an unavailable
// provider never prevents Grom from starting, and keeps no tokens: only the
// verified identity claims leave this package.
package oidc

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
	"github.com/jfxdev/grom/backend/internal/constants"
	identityapp "github.com/jfxdev/grom/backend/internal/identity/application"
	"golang.org/x/oauth2"
)

type Config struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	RedirectURL  string
	Scopes       []string
	GroupsClaim  string
	// HTTPClient is used for discovery, key, token, and userinfo requests.
	HTTPClient *http.Client
}

type Provider struct {
	config Config
	client *http.Client

	mu       sync.Mutex
	provider *gooidc.Provider
	verifier *gooidc.IDTokenVerifier
	oauth    *oauth2.Config
}

func New(config Config) (*Provider, error) {
	if config.Issuer == "" || config.ClientID == "" || config.RedirectURL == "" {
		return nil, errors.New("OpenID Connect issuer, client ID, and redirect URL are required")
	}
	if config.GroupsClaim == "" {
		config.GroupsClaim = constants.OIDCDefaultGroups
	}
	client := config.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: constants.OIDCExchangeTimeout}
	}
	return &Provider{config: config, client: client}, nil
}

func (p *Provider) Issuer() string { return p.config.Issuer }

// discover loads the provider metadata once. A failure is not cached, so the
// next sign-in retries discovery.
func (p *Provider) discover(ctx context.Context) (*gooidc.Provider, *gooidc.IDTokenVerifier, *oauth2.Config, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.provider != nil {
		return p.provider, p.verifier, p.oauth, nil
	}
	discoveryContext, cancel := context.WithTimeout(ctx, constants.OIDCExchangeTimeout)
	defer cancel()
	// go-oidc refreshes signing keys with a background context and this
	// client, so the request context only bounds discovery itself.
	provider, err := gooidc.NewProvider(gooidc.ClientContext(discoveryContext, p.client), p.config.Issuer)
	if err != nil {
		return nil, nil, nil, providerError("discover OpenID Connect provider", err)
	}
	p.provider = provider
	p.verifier = provider.Verifier(&gooidc.Config{ClientID: p.config.ClientID})
	p.oauth = &oauth2.Config{
		ClientID: p.config.ClientID, ClientSecret: p.config.ClientSecret,
		Endpoint: provider.Endpoint(), RedirectURL: p.config.RedirectURL, Scopes: p.config.Scopes,
	}
	if p.config.ClientSecret == "" {
		// A public client authenticates the exchange with PKCE alone.
		p.oauth.Endpoint.AuthStyle = oauth2.AuthStyleInParams
	}
	return p.provider, p.verifier, p.oauth, nil
}

func (p *Provider) AuthorizationURL(ctx context.Context, state, nonce, codeVerifier string) (string, error) {
	_, _, oauthConfig, err := p.discover(ctx)
	if err != nil {
		return "", err
	}
	return oauthConfig.AuthCodeURL(state, gooidc.Nonce(nonce), oauth2.S256ChallengeOption(codeVerifier)), nil
}

// Exchange redeems the code with its PKCE verifier and verifies the ID token.
// nonceDigest is the stored digest of the nonce sent with the authorization
// request; the plaintext nonce is never kept.
func (p *Provider) Exchange(ctx context.Context, code, codeVerifier, nonceDigest string) (identityapp.OIDCClaims, error) {
	provider, verifier, oauthConfig, err := p.discover(ctx)
	if err != nil {
		return identityapp.OIDCClaims{}, err
	}
	exchangeContext, cancel := context.WithTimeout(gooidc.ClientContext(ctx, p.client), constants.OIDCExchangeTimeout)
	defer cancel()
	token, err := oauthConfig.Exchange(exchangeContext, code, oauth2.VerifierOption(codeVerifier))
	if err != nil {
		return identityapp.OIDCClaims{}, providerError("exchange authorization code", err)
	}
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok || rawIDToken == "" {
		return identityapp.OIDCClaims{}, errors.New("token response has no ID token")
	}
	idToken, err := verifier.Verify(exchangeContext, rawIDToken)
	if err != nil {
		return identityapp.OIDCClaims{}, providerError("verify ID token", err)
	}
	if idToken.Nonce == "" ||
		subtle.ConstantTimeCompare([]byte(identityapp.OIDCDigest(idToken.Nonce)), []byte(nonceDigest)) != 1 {
		return identityapp.OIDCClaims{}, errors.New("ID token nonce does not match")
	}
	raw := map[string]json.RawMessage{}
	if err := idToken.Claims(&raw); err != nil {
		return identityapp.OIDCClaims{}, errors.New("decode ID token claims failed")
	}
	claims := parseClaims(raw, p.config.GroupsClaim)
	claims.Subject = idToken.Subject
	_, hasGroups := raw[p.config.GroupsClaim]
	if (claims.Email == "" || !hasGroups) && provider.UserInfoEndpoint() != "" {
		userInfo, userInfoErr := provider.UserInfo(exchangeContext, oauth2.StaticTokenSource(token))
		if userInfoErr != nil {
			return identityapp.OIDCClaims{}, providerError("read userinfo", userInfoErr)
		}
		if userInfo.Subject != idToken.Subject {
			return identityapp.OIDCClaims{}, errors.New("userinfo subject does not match the ID token")
		}
		extra := map[string]json.RawMessage{}
		if err := userInfo.Claims(&extra); err != nil {
			return identityapp.OIDCClaims{}, errors.New("decode userinfo claims failed")
		}
		merged := parseClaims(extra, p.config.GroupsClaim)
		if claims.Email == "" {
			claims.Email, claims.EmailVerified = merged.Email, merged.EmailVerified
		}
		if claims.PreferredUsername == "" {
			claims.PreferredUsername = merged.PreferredUsername
		}
		if !hasGroups {
			claims.Groups = merged.Groups
		}
	}
	return claims, nil
}

// providerError reduces a provider failure to a fixed category and, when
// available, the HTTP status. Provider response text can echo the
// authorization code or other request data, so it never leaves this package
// and never reaches a log.
func providerError(operation string, err error) error {
	var retrieve *oauth2.RetrieveError
	var urlError *url.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%s failed: timed out", operation)
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("%s failed: canceled", operation)
	case errors.As(err, &retrieve) && retrieve.Response != nil:
		return fmt.Errorf("%s failed: provider returned HTTP %d", operation, retrieve.Response.StatusCode)
	case errors.As(err, &urlError):
		return fmt.Errorf("%s failed: provider unreachable", operation)
	default:
		return fmt.Errorf("%s failed: invalid provider response", operation)
	}
}

func parseClaims(raw map[string]json.RawMessage, groupsClaim string) identityapp.OIDCClaims {
	var claims identityapp.OIDCClaims
	_ = json.Unmarshal(raw["email"], &claims.Email)
	_ = json.Unmarshal(raw["preferred_username"], &claims.PreferredUsername)
	claims.EmailVerified = parseBool(raw["email_verified"])
	claims.Groups = parseGroups(raw[groupsClaim])
	return claims
}

// parseBool accepts a JSON boolean or the string "true", which some
// providers send for email_verified.
func parseBool(raw json.RawMessage) bool {
	var value bool
	if json.Unmarshal(raw, &value) == nil {
		return value
	}
	var text string
	return json.Unmarshal(raw, &text) == nil && strings.EqualFold(text, "true")
}

// parseGroups accepts a list of strings or a single string; anything else
// grants no groups.
func parseGroups(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var list []any
	if json.Unmarshal(raw, &list) == nil {
		groups := make([]string, 0, len(list))
		for _, item := range list {
			if group, ok := item.(string); ok {
				groups = append(groups, group)
			}
		}
		return groups
	}
	var single string
	if json.Unmarshal(raw, &single) == nil && single != "" {
		return []string{single}
	}
	return nil
}

var _ identityapp.OIDCProvider = (*Provider)(nil)
