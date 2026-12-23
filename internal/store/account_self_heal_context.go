package store

import "context"

type selfHealProbeContextKey struct{}

func WithSelfHealProbe(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, selfHealProbeContextKey{}, token)
}

func SelfHealProbeToken(ctx context.Context) string {
	token, _ := ctx.Value(selfHealProbeContextKey{}).(string)
	return token
}
