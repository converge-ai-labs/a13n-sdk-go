package a13n

import (
	"context"
	"errors"
)

// Login establishes a cookie session and stores its CSRF token for mutations.
func (r AuthResource) Login(ctx context.Context, credentials LoginInput, opts ...RequestOption) (*LoginOutput, error) {
	if r.client.session == nil {
		return nil, errors.New("a13n: use NewLoginSessionClient before signing in")
	}
	result, err := r.login(ctx, credentials, opts...)
	if err == nil {
		if result == nil || result.CSRFToken == "" {
			return nil, ErrProtocol
		}
		r.client.session.setToken(result.CSRFToken)
	}
	return result, err
}

// Get returns the current login session and refreshes its CSRF token.
func (r AuthSessionResource) Get(ctx context.Context, opts ...RequestOption) (*SessionProfile, error) {
	result, err := r.get(ctx, opts...)
	if err == nil && result != nil && r.client.session != nil {
		r.client.session.setToken(result.CSRFToken)
	}
	return result, err
}

// Logout ends the current login session. A browser redirect, if returned, is data.
func (r AuthResource) Logout(ctx context.Context, opts ...RequestOption) (*LogoutRedirect, error) {
	result, err := r.logout(ctx, opts...)
	if err == nil && r.client.session != nil {
		r.client.session.setToken("")
	}
	return result, err
}
