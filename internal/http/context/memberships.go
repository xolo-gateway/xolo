package context

import (
	"context"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

const (
	keyMemberships      contextKey = "memberships"
	keyMembershipsError contextKey = "memberships_error"
)

// Memberships returns the memberships of the current user. None may also mean
// that they could not be read: a caller that would deny or attribute something
// on their absence checks MembershipsError first.
func Memberships(ctx context.Context) []model.Membership {
	memberships, ok := ctx.Value(keyMemberships).([]model.Membership)
	if !ok {
		return nil
	}
	return memberships
}

func SetMemberships(ctx context.Context, memberships []model.Membership) context.Context {
	return context.WithValue(ctx, keyMemberships, memberships)
}

// MembershipsError returns the failure that kept the memberships of the
// current user from being read, nil when they were.
func MembershipsError(ctx context.Context) error {
	err, _ := ctx.Value(keyMembershipsError).(error)
	return err
}

func SetMembershipsError(ctx context.Context, err error) context.Context {
	return context.WithValue(ctx, keyMembershipsError, err)
}
