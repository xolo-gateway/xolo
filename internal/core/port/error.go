package port

import (
	"errors"
	"fmt"
)

var (
	ErrNotFound      = errors.New("not found")
	ErrCanceled      = errors.New("canceled")
	ErrAlreadyExists = errors.New("already exists")
	ErrNotAllowed    = errors.New("not allowed")

	// ErrInvalid signals a syntactically well-formed value that the domain
	// refuses: an unknown permission code, a role belonging to another
	// organization, a malformed slug...
	ErrInvalid = errors.New("invalid")

	// ErrParentNotFound signals that the tenant or organization a resource
	// hangs from does not exist in the requested scope.
	ErrParentNotFound = errors.New("parent not found")

	// ErrLastOwner refuses a change that would leave a tenant or an
	// organization without an active owner.
	ErrLastOwner = fmt.Errorf("last owner: %w", ErrNotAllowed)

	// ErrInvalidHostname refuses a malformed hostname.
	ErrInvalidHostname = fmt.Errorf("invalid hostname: %w", ErrNotAllowed)

	// ErrEmailTaken refuses an email another account of the tenant holds.
	// It sets the email apart from the other uniqueness conflicts, such as
	// an identity bound to another account.
	ErrEmailTaken = fmt.Errorf("email already used: %w", ErrAlreadyExists)

	// ErrTeamNameConflict signals a team slug and a model name of the same
	// organization that would make "<org>/<team>/<model>" names ambiguous.
	ErrTeamNameConflict = fmt.Errorf("conflicts with a team slug or a model name: %w", ErrAlreadyExists)

	// ErrTeamHasMiddlewares refuses to delete a team that alone holds a
	// middleware, or to detach that middleware from it: detached from every
	// team, the middleware would run for every request of the organization.
	ErrTeamHasMiddlewares = fmt.Errorf("middlewares are attached to the team alone: %w", ErrNotAllowed)

	// ErrRoleGrantedByEnrollment refuses to delete a custom role an
	// enrollment rule grants: the rule would then fail on every sign-in.
	ErrRoleGrantedByEnrollment = fmt.Errorf("role granted by an enrollment rule: %w", ErrNotAllowed)

	// ErrPublicEmailDomain refuses an enrollment rule on the domain of a
	// mailbox provider open to anyone.
	ErrPublicEmailDomain = fmt.Errorf("public email domain: %w", ErrInvalid)

	// ErrPlatformAdminProtected refuses any provisioning change to a platform
	// administrator: provisioning never acts on platform-wide privileges.
	ErrPlatformAdminProtected = fmt.Errorf("platform admin protected: %w", ErrNotAllowed)

	// ErrOwnershipDenied refuses a write to a family the ownership policy
	// reserves to another write authority.
	ErrOwnershipDenied = fmt.Errorf("family owned by another write authority: %w", ErrNotAllowed)

	// ErrInvalidCursor refuses a cursor that was altered, issued for another
	// collection, limit or feed, or that points past the feed.
	ErrInvalidCursor = errors.New("invalid cursor")

	// ErrCursorExpired signals a cursor older than its lifetime or than the
	// retained events: the consumer must rebuild from an inventory.
	ErrCursorExpired = errors.New("cursor expired")

	// ErrInvalidPrecondition refuses a malformed or unsupported precondition.
	ErrInvalidPrecondition = errors.New("invalid precondition")

	// ErrPreconditionFailed signals an If-Match that does not designate the
	// current revision of the resource.
	ErrPreconditionFailed = errors.New("precondition failed")
)

var (
	// ErrWebhookLeaseLost signals a delivery result recorded after its lease
	// expired, or after the subscription was reset or deleted.
	ErrWebhookLeaseLost = errors.New("webhook lease lost")

	// ErrWebhookCapacity refuses a subscription beyond the tenant's limit.
	ErrWebhookCapacity = errors.New("webhook capacity reached")
)
