package httpx

import (
	"context"

	"panel/internal/rbac"
	"panel/internal/store"
)

type ctxKey int

const (
	keyRequestID ctxKey = iota
	keyUser
	keySession
	keyGrants
)

func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, keyRequestID, id)
}

func RequestID(ctx context.Context) string {
	s, _ := ctx.Value(keyRequestID).(string)
	return s
}

// WithPrincipal attaches the authenticated user, their session and resolved
// grants to the request context.
func WithPrincipal(ctx context.Context, u *store.User, s *store.Session, g *rbac.Set) context.Context {
	ctx = context.WithValue(ctx, keyUser, u)
	ctx = context.WithValue(ctx, keySession, s)
	return context.WithValue(ctx, keyGrants, g)
}

func User(ctx context.Context) *store.User {
	u, _ := ctx.Value(keyUser).(*store.User)
	return u
}

func Session(ctx context.Context) *store.Session {
	s, _ := ctx.Value(keySession).(*store.Session)
	return s
}

func Grants(ctx context.Context) *rbac.Set {
	g, _ := ctx.Value(keyGrants).(*rbac.Set)
	return g
}
