package mcp

import (
	"context"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
)

type principalKey struct{}

type accessKey struct {
	principal       foundation.PrincipalRef
	id              foundation.ID
	lifecycleConfig bool
}

// WithPrincipal attaches the access-key principal authenticated by the HTTP
// layer. Tools never fall back to another identity when it is absent.
func WithPrincipal(ctx context.Context, principal foundation.PrincipalRef) context.Context {
	return WithAccessKey(ctx, principal, "", false)
}

func WithAccessKey(ctx context.Context, principal foundation.PrincipalRef, id foundation.ID, lifecycleConfig bool) context.Context {
	return context.WithValue(ctx, principalKey{}, accessKey{principal, id, lifecycleConfig})
}

func principalFromContext(ctx context.Context) (foundation.PrincipalRef, error) {
	key, ok := ctx.Value(principalKey{}).(accessKey)
	if !ok || key.principal.Kind == "" || key.principal.ID == "" {
		return foundation.PrincipalRef{}, errUnauthenticated
	}
	return key.principal, nil
}

func lifecycleConfigKeyID(ctx context.Context) foundation.ID {
	key, _ := ctx.Value(principalKey{}).(accessKey)
	if key.principal.Kind == constants.PrincipalServiceAccount && key.lifecycleConfig {
		return key.id
	}
	return ""
}
