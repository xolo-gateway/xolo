package pipeline

import (
	"context"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
)

// ModelAccess decides whether the request running a pipeline may reach a
// model by name.
type ModelAccess interface {
	// CanUse reports whether the request may use the model name designates,
	// as a node gives it: bare, qualified with the organization, with the
	// request's team, or a personal "~/" name.
	CanUse(ctx context.Context, name string) (bool, error)
}

// ModelAccessError reports a model a pipeline reached without access.
type ModelAccessError struct {
	Name string
}

func (e *ModelAccessError) Error() string {
	return "model '" + e.Name + "' not available to this request"
}

// checkModelAccess allows a model name reached by a node: one of the static
// references of a delegating graph, or a model the request can use itself.
func (ec ExecutionContext) checkModelAccess(ctx context.Context, name string) error {
	if ec.Access == nil {
		return nil
	}
	if _, delegated := ec.Delegated[ec.refKey(name)]; delegated {
		return nil
	}
	ok, err := ec.Access.CanUse(ctx, name)
	if err != nil {
		return errors.WithStack(err)
	}
	if !ok {
		return errors.WithStack(&ModelAccessError{Name: name})
	}
	return nil
}

// Delegates reports whether name is a static reference of the delegating
// graph being run, which the request may reach without access of its own.
func (ec ExecutionContext) Delegates(name string) bool {
	_, ok := ec.Delegated[ec.refKey(name)]
	return ok
}

// Delegating returns the context for running graph as a graph that delegates
// its static references: an organization virtual model or a middleware.
func (ec ExecutionContext) Delegating(graph *model.PipelineGraph) ExecutionContext {
	return ec.delegating(graph)
}

// delegating returns the context for running graph as a graph that delegates
// its static references: an organization virtual model or a middleware.
func (ec ExecutionContext) delegating(graph *model.PipelineGraph) ExecutionContext {
	ec.Delegated = map[string]struct{}{}
	for _, ref := range model.StaticModelRefs(graph) {
		ec.Delegated[ec.refKey(ref)] = struct{}{}
	}
	return ec
}

// checking returns the context for running a graph that delegates nothing, a
// personal virtual model.
func (ec ExecutionContext) checking() ExecutionContext {
	ec.Delegated = nil
	return ec
}

// refKey normalizes a model name for the delegation set: a name of the
// request's organization, bare or qualified, its team segment dropped, keys
// on its local name; another organization's on its qualified name.
func (ec ExecutionContext) refKey(name string) string {
	n, ok := ec.parseModelName(name)
	if !ok {
		return name
	}
	if n.Org == "" || n.Org == ec.OrgSlug {
		return n.Local
	}
	return n.OrgLevel().String()
}

// withoutTeam drops the request's team segment from a model name.
func (ec ExecutionContext) withoutTeam(name string) string {
	n, ok := ec.parseModelName(name)
	if !ok {
		return name
	}
	return n.OrgLevel().String()
}

// parseModelName parses a model name a node gives. The only team segment it
// reads is the request's: a node naming another team names nothing it can
// reach, and the resolution fails.
func (ec ExecutionContext) parseModelName(name string) (model.ModelName, bool) {
	return model.ParseModelName(name, func(org, segment string) bool {
		return org == ec.OrgSlug && ec.TeamSlug != "" && segment == ec.TeamSlug
	})
}

// pluginModelAccess returns the access the calls of a plugin to the host are
// held to while it serves a node of this execution: those of the request, read
// from ctx, the request's context. Nil when they are not checked: when the
// execution checks nothing, and in a graph that delegates access, an
// organization virtual model or a middleware, whose author configured the
// plugin node and the models it calls. In a personal virtual model, a plugin
// reaches only what the request may use itself, as a model node does.
func (ec ExecutionContext) pluginModelAccess(ctx context.Context) ModelAccess {
	if ec.Access == nil || ec.Delegated != nil {
		return nil
	}
	return BindModelAccess(ctx, ec.Access)
}

// BindModelAccess binds access to the request ctx is the context of: the
// returned access checks a name with that request's values whatever context
// it is called with, and WithRequestValues resolves it with them. Nil for a
// nil access.
func BindModelAccess(ctx context.Context, access ModelAccess) ModelAccess {
	if access == nil {
		return nil
	}
	return boundModelAccess{access: access, values: context.WithoutCancel(ctx)}
}

// boundModelAccess checks a model name against the access of a request, from
// a call of a plugin to the host: that call's context carries none of the
// request's values (its tenant, its permissions, the tenant settings), which
// are read from the request's context instead.
type boundModelAccess struct {
	access ModelAccess
	values context.Context
}

func (b boundModelAccess) CanUse(ctx context.Context, name string) (bool, error) {
	return b.access.CanUse(valuesFrom{Context: ctx, values: b.values}, name)
}

// valuesFrom is ctx, its deadline and cancellation included, whose values are
// looked up in values first.
type valuesFrom struct {
	context.Context
	values context.Context
}

func (c valuesFrom) Value(key any) any {
	if v := c.values.Value(key); v != nil {
		return v
	}
	return c.Context.Value(key)
}

// WithRequestValues returns ctx with the values of the request access was
// bound to by the pipeline, for a call of a plugin to the host: the model it
// names must then be resolved as the access check read it, in the request's
// tenant. ctx is returned as is for an access bound to no request.
func WithRequestValues(ctx context.Context, access ModelAccess) context.Context {
	bound, ok := access.(boundModelAccess)
	if !ok {
		return ctx
	}
	return valuesFrom{Context: ctx, values: bound.values}
}

type pluginModelAccessKey struct{}

// WithPluginModelAccess sets the access the calls of a plugin to the host are
// held to, for the call to the plugin ctx is used for. A nil access sets none.
func WithPluginModelAccess(ctx context.Context, access ModelAccess) context.Context {
	if access == nil {
		return ctx
	}
	return context.WithValue(ctx, pluginModelAccessKey{}, access)
}

// PluginModelAccess returns the access the calls of a plugin to the host are
// held to, for the call of the host to the plugin ctx is the context of: the
// host issues the plugin a capability for that call, which carries it. Nil
// when the call holds them to none.
func PluginModelAccess(ctx context.Context) ModelAccess {
	access, _ := ctx.Value(pluginModelAccessKey{}).(ModelAccess)
	return access
}
