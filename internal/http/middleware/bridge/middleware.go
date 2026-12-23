package bridge

import (
	"context"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"

	"github.com/bornholm/go-x/slogx"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/service"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/common"
	"github.com/xolo-gateway/xolo/internal/http/middleware/authn"
)

// Options configures how the bridge turns an authenticated identity into a
// Xolo user.
type Options struct {
	// ActiveByDefault is the initial state of an account created here. An
	// inactive account exists but is refused by the authorization middleware
	// until an administrator activates it.
	ActiveByDefault bool

	// AutoCreateUsers allows an identity unknown to Xolo to get an account on
	// its first successful authentication. When false, only pre-provisioned
	// identities can sign in, with three exceptions: DefaultAdmins, so a fresh
	// instance can still be bootstrapped; applications, whose shadow user
	// follows the application's lifecycle; and an address named by a pending
	// targeted invitation, which stands for pre-provisioning.
	AutoCreateUsers bool

	// DefaultAdmins lists the e-mail addresses that are granted the platform
	// admin role on sign-in.
	DefaultAdmins []string

	// Managed signs members in as the control plane declared them: see
	// service.LoginPolicy.Managed. Set when the control plane owns members.
	Managed bool

	// Transactions opens the transaction that creates, links or updates an
	// account. Defaults to the user store when it can open one.
	Transactions port.ProvisioningTransaction

	// Enrollment applies the enrollment rules to the identities it resolves.
	// Nil when memberships belong to the control plane.
	Enrollment *service.EnrollmentService
}

func Middleware(userStore port.UserStore, inviteStore port.InviteStore, emitter port.EventEmitter, opts Options) func(http.Handler) http.Handler {
	transactions := opts.Transactions
	if transactions == nil {
		transactions, _ = userStore.(port.ProvisioningTransaction)
	}
	resolver := service.NewIdentityResolver(userStore, inviteStore, transactions)
	policy := service.LoginPolicy{
		AutoCreate:      opts.AutoCreateUsers,
		ActiveByDefault: opts.ActiveByDefault,
		DefaultAdmins:   opts.DefaultAdmins,
		Managed:         opts.Managed,
	}

	emitLoginFailed := func(ctx context.Context, authnUser *authn.User, reason string) {
		if emitter == nil || authnUser == nil {
			return
		}
		emitter.Emit(ctx, model.NewEvent(model.EventSourcePlatform, model.EventTypeAuthLoginFailed,
			model.WithEventSeverity(model.SeverityWarning),
			model.WithEventMessage("Échec de connexion: "+reason),
			model.WithEventAttribute("email", authnUser.Email),
			model.WithEventAttribute("provider", authnUser.Provider),
			model.WithEventAttribute("reason", reason),
		))
	}

	return func(h http.Handler) http.Handler {
		var fn http.HandlerFunc = func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			authnUser := authn.ContextUser(ctx)
			if authnUser == nil {
				common.HandleError(w, r, common.NewHTTPError(http.StatusUnauthorized))
				return
			}

			// The tenant middleware runs before this one and answers 404 when it
			// resolves none, so a request reaching here always carries one.
			tenant := httpCtx.Tenant(ctx)
			if tenant == nil {
				common.HandleError(w, r, common.NewHTTPError(http.StatusNotFound))
				return
			}

			var (
				user    model.User
				created bool
				err     error
			)
			switch {
			case authnUser.AccountID != "":
				// An API token designates its owner: nothing to resolve, nothing
				// to provision.
				user, err = userStore.GetUserByID(ctx, model.UserID(authnUser.AccountID))
				if err == nil && user.TenantID() != tenant.ID() {
					err = errors.WithStack(port.ErrNotFound)
				}
				if errors.Is(err, port.ErrNotFound) {
					emitLoginFailed(ctx, authnUser, "le propriétaire du jeton est introuvable ou appartient à un autre tenant")
					common.HandleError(w, r, common.NewHTTPError(http.StatusUnauthorized))
					return
				}
			case authnUser.Provider == "" || authnUser.Subject == "":
				// Without both, the identity would designate every account no
				// sign-in is linked to.
				emitLoginFailed(ctx, authnUser, "identité sans fournisseur ou sans sujet")
				common.HandleError(w, r, common.NewHTTPError(http.StatusUnauthorized))
				return
			default:
				user, created, err = resolver.ResolveAccount(ctx, tenant.ID(), service.AuthenticatedIdentity{
					Provider:      authnUser.Provider,
					Subject:       authnUser.Subject,
					Issuer:        authnUser.Issuer,
					Email:         authnUser.Email,
					EmailVerified: authnUser.EmailVerified,
					DisplayName:   authnUser.DisplayName,
				}, policy)
			}
			if err != nil {
				switch {
				case errors.Is(err, service.ErrAccountCreationDisabled):
					emitLoginFailed(ctx, authnUser, "aucun compte ne correspond à cette identité et la création automatique est désactivée")
					common.HandleError(w, r, common.NewError(
						"user account auto-creation is disabled",
						"Aucun compte Xolo n'est associé à cette identité. Contactez un administrateur pour qu'il vous crée un accès.",
						http.StatusForbidden,
					))
				case errors.Is(err, port.ErrEmailTaken):
					emitLoginFailed(ctx, authnUser, "un compte existe déjà avec cette adresse email")
					common.HandleError(w, r, common.NewError(
						"email already used",
						"Un compte existe déjà avec cette adresse email. Contactez un administrateur pour faire fusionner vos comptes.",
						http.StatusConflict,
					))
				case errors.Is(err, port.ErrAlreadyExists):
					// ErrIdentityConflict, or an identity or sign-in already
					// bound to another account: nothing to do with the email.
					emitLoginFailed(ctx, authnUser, "cette identité est déjà rattachée à un autre compte ou ne désigne aucun compte sans ambiguïté")
					common.HandleError(w, r, common.NewError(
						"identity conflict",
						"Cette identité ne peut pas être rattachée à votre compte Xolo. Contactez un administrateur.",
						http.StatusConflict,
					))
				default:
					common.HandleError(w, r, err)
				}
				return
			}

			if opts.Enrollment != nil && authnUser.AccountID == "" && authnUser.Provider != model.ApplicationProvider {
				user = enroll(ctx, opts.Enrollment, userStore, emitter, tenant.ID(), user, created, authnUser)
			}

			ctx = httpCtx.SetUser(ctx, user)
			r = r.WithContext(ctx)

			h.ServeHTTP(w, r)
		}

		return fn
	}
}

// enroll applies the enrollment rules and returns the account as it stands
// afterwards. A rule that fails does not refuse the identity: it authenticated,
// and the rule is tried again on a later request.
func enroll(ctx context.Context, enrollment *service.EnrollmentService, userStore port.UserStore, emitter port.EventEmitter, tenantID model.TenantID, user model.User, created bool, authnUser *authn.User) model.User {
	identity := model.EnrollmentIdentity{Email: authnUser.Email, EmailVerified: authnUser.EmailVerified, NewAccount: created}
	// A claim of a provider proving no issuer says nothing: on GitHub, the
	// person writes their profile themselves.
	if authnUser.Issuer != "" {
		compared, err := enrollment.ComparedClaims(ctx, tenantID)
		if err != nil {
			slog.ErrorContext(ctx, "could not read the claims enrollment rules compare", slogx.Error(err))
		}
		if len(compared) > 0 {
			claims, dropped := authnUser.ClaimSet(compared)
			// The proven issuer stands for the iss claim: a profile endpoint
			// may omit it, as Google's does. The claims belong to the session
			// or the token: they are copied, not completed.
			if len(compared["iss"]) > 0 {
				claims = maps.Clone(claims)
				if claims == nil {
					claims = authn.Claims{}
				}
				claims["iss"] = []string{authnUser.Issuer}
				dropped = slices.DeleteFunc(dropped, func(name string) bool { return name == "iss" })
			}
			identity.Claims = claims
			// A claim no rule compares matches none, whether kept or not.
			dropped = slices.DeleteFunc(dropped, func(name string) bool { return len(compared[name]) == 0 })
			if len(dropped) > 0 {
				slog.WarnContext(ctx, "claims too large are ignored by enrollment rules", slog.Any("claims", dropped), slog.String("provider", authnUser.Provider))
			}
		}
	}
	enrollments, stale, err := enrollment.Enroll(ctx, tenantID, user, identity)
	if err != nil {
		slog.ErrorContext(ctx, "could not apply enrollment rules", slogx.Error(err), slog.String("user", string(user.ID())))
	}
	if emitter != nil {
		for _, e := range enrollments {
			emitter.Emit(ctx, model.NewEvent(model.EventSourcePlatform, model.EventTypeMemberEnrolled,
				model.WithEventOrg(e.Rule.OrgID()),
				model.WithEventUser(user.ID()),
				model.WithEventSeverity(model.SeverityInfo),
				model.WithEventMessage("Membre inscrit par la règle "+e.Rule.Name()),
				model.WithEventAttribute("rule", string(e.Rule.ID())),
				model.WithEventAttribute("rule_name", e.Rule.Name()),
				model.WithEventAttribute("role", e.Role.Name()),
				model.WithEventAttribute("activated", strconv.FormatBool(e.Activated)),
			))
		}
	}
	// Only an activation writes the account, this request's or a concurrent
	// one's: an enrollment writes its membership.
	if !stale {
		return user
	}
	account, err := userStore.GetUserByID(ctx, user.ID())
	if err != nil {
		slog.ErrorContext(ctx, "could not read an enrolled account", slogx.Error(err), slog.String("user", string(user.ID())))
		return user
	}
	return account
}
