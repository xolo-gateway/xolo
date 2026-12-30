package plugin

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"slices"
	"sync"
	"time"

	"github.com/xolo-gateway/xolo/internal/pipeline"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// capabilityGrace is how long a capability stays valid after the call it was
// issued for has returned, so that the work the plugin started for that call
// (an event emitted in a goroutine, say) can still reach the host.
const capabilityGrace = 30 * time.Second

// capabilitySweepInterval bounds how often expired capabilities are dropped.
const capabilitySweepInterval = 10 * time.Second

// ScopeGrant is what a plugin may reach on the host while it serves one call
// of the host: the scopes of that call, and nothing else.
type ScopeGrant struct {
	// OrgID is the organization of the call: the one whose models the plugin
	// may list and call, and in which it may emit events. Empty for a call
	// outside any organization (a personal plugin UI).
	OrgID string
	// UserID is the user the call acts for, empty for none.
	UserID string
	// SecretScopes are the scope IDs whose secrets the plugin may read and
	// write: the owner of the graph and the personal scope of the user.
	SecretScopes []string
	// ConfigScopes are the scope IDs whose plugin UI config the plugin may
	// read and write. Empty outside a plugin UI request.
	ConfigScopes []string
	// Models is the access of the request the call serves, which the models
	// the plugin lists and calls are held to: those of a node of a personal
	// virtual model (see pipeline.PluginModelAccess). Nil holds them to none,
	// for a node of a graph that delegates access and for a plugin UI.
	Models pipeline.ModelAccess
	// UI is set by the host on the grant of a request relayed to the UI of
	// the plugin, and never on the grant of a pipeline call: what the plugin
	// writes with it is written by the member using that UI.
	UI bool
	// PipelineFamilies are the pipeline families (model.FamilyVirtualModel,
	// model.FamilyMiddleware) the member of a plugin UI may edit in OrgID:
	// the node secrets read and written in the scope of the organization are
	// held to them. Empty outside a plugin UI request.
	PipelineFamilies []string
}

// administers reports whether a secret read from or written to scope with the
// grant is that of a pipeline an administrator of the organization edits: from
// the UI of the plugin, in the scope of the organization. The secrets a plugin
// reads and writes while it serves a pipeline call, and the personal ones, are
// its own runtime state.
func (g ScopeGrant) administers(scope string) bool {
	return g.UI && g.OrgID != "" && scope == g.OrgID
}

// requestGrant is the grant of a pipeline call: the organization and the
// user of the request, the secrets of the graph owner and of the user. A
// pipeline call has no UI config to read: the node config travels with it.
func requestGrant(rc *proto.RequestContext) ScopeGrant {
	grant := ScopeGrant{OrgID: rc.GetOrgId(), UserID: rc.GetUserId()}
	if scope := rc.GetSecretScopeId(); scope != "" {
		grant.SecretScopes = append(grant.SecretScopes, scope)
	}
	if user := rc.GetUserId(); user != "" && !slices.Contains(grant.SecretScopes, PersonalScope(user)) {
		grant.SecretScopes = append(grant.SecretScopes, PersonalScope(user))
	}
	return grant
}

// PersonalScope is the scope ID of a user's personal graphs and secrets.
func PersonalScope(userID string) string {
	return "~:" + userID
}

func (g ScopeGrant) allowsSecretScope(scope string) bool {
	return scope != "" && slices.Contains(g.SecretScopes, scope)
}

func (g ScopeGrant) allowsConfigScope(scope string) bool {
	return scope != "" && slices.Contains(g.ConfigScopes, scope)
}

// allowsOrg reports whether the call's organization is orgID.
func (g ScopeGrant) allowsOrg(orgID string) bool {
	return orgID != "" && orgID == g.OrgID
}

// allowsUser reports whether userID is the call's user, or empty: the host then
// attributes the request to the call's user.
func (g ScopeGrant) allowsUser(userID string) bool {
	return userID == "" || userID == g.UserID
}

type capability struct {
	grant     ScopeGrant
	inFlight  int
	expiresAt time.Time
}

// capabilities holds the capabilities issued to one loaded plugin. A
// capability is only valid on the host connection of that plugin: another
// plugin cannot use one it has learned.
type capabilities struct {
	mu        sync.Mutex
	entries   map[string]*capability
	lastSweep time.Time
	now       func() time.Time
}

func newCapabilities() *capabilities {
	return &capabilities{entries: map[string]*capability{}, now: time.Now}
}

// issue returns a new capability for grant, valid until release is called
// and capabilityGrace after that.
func (c *capabilities) issue(grant ScopeGrant) (string, func()) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		// crypto/rand never fails on the supported platforms.
		panic(err)
	}
	token := hex.EncodeToString(raw)

	c.mu.Lock()
	c.sweepLocked()
	entry := &capability{grant: grant, inFlight: 1}
	c.entries[token] = entry
	c.mu.Unlock()

	var once sync.Once
	return token, func() {
		once.Do(func() {
			c.mu.Lock()
			entry.inFlight--
			entry.expiresAt = c.now().Add(capabilityGrace)
			c.mu.Unlock()
		})
	}
}

// lookup returns the grant of a valid capability.
func (c *capabilities) lookup(token string) (ScopeGrant, bool) {
	if token == "" {
		return ScopeGrant{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[token]
	if !ok || (entry.inFlight == 0 && !c.now().Before(entry.expiresAt)) {
		return ScopeGrant{}, false
	}
	return entry.grant, true
}

func (c *capabilities) sweepLocked() {
	now := c.now()
	if now.Sub(c.lastSweep) < capabilitySweepInterval {
		return
	}
	c.lastSweep = now
	for token, entry := range c.entries {
		if entry.inFlight == 0 && !now.Before(entry.expiresAt) {
			delete(c.entries, token)
		}
	}
}

// grantFromIncoming returns the grant of the capability a call to the host
// carries.
func (c *capabilities) grantFromIncoming(ctx context.Context) (ScopeGrant, bool) {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return ScopeGrant{}, false
	}
	values := md.Get(pluginsdk.CapabilityMetadataKey)
	if len(values) != 1 {
		return ScopeGrant{}, false
	}
	return c.lookup(values[0])
}

// requestContextHolder is implemented by every input of a pipeline call.
type requestContextHolder interface {
	GetCtx() *proto.RequestContext
}

// interceptor issues a capability to every call of the host to the plugin
// that carries a request context, scoped to that request.
func (c *capabilities) interceptor(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	holder, ok := req.(requestContextHolder)
	if !ok || holder.GetCtx() == nil {
		return invoker(ctx, method, req, reply, cc, opts...)
	}
	grant := requestGrant(holder.GetCtx())
	grant.Models = pipeline.PluginModelAccess(ctx)
	token, release := c.issue(grant)
	defer release()
	return invoker(withOutgoingCapability(ctx, token), method, req, reply, cc, opts...)
}

// withOutgoingCapability sets token as the only capability of the call,
// replacing any the context already carried.
func withOutgoingCapability(ctx context.Context, token string) context.Context {
	md, _ := metadata.FromOutgoingContext(ctx)
	md = md.Copy()
	md.Set(pluginsdk.CapabilityMetadataKey, token)
	return metadata.NewOutgoingContext(ctx, md)
}
