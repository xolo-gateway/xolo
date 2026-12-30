package plugin

import (
	"context"
	"log/slog"

	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	protobuf "google.golang.org/protobuf/proto"
)

// pluginBoundHostService serves the shared host service to a single plugin.
//
// Every plugin reaches the host over its own broker, so the host knows which
// plugin is calling: the name the plugin declared when it was loaded, unique
// among the loaded plugins. A request naming another plugin is refused, so a
// plugin only reaches its own secrets and UI config, and the events it emits
// are attributed to it whatever it declares.
//
// The host also answers a plugin only for the call it is serving: each call of
// the host to the plugin, and each request relayed to its UI, carries a
// capability scoped to that call (see capabilities). A request without a valid
// capability, or naming an organization, a user or a scope outside it, is
// refused, so a plugin cannot reach another tenant's data by naming it.
type pluginBoundHostService struct {
	*XoloHostService
	pluginName   string
	capabilities *capabilities
}

// boundTo returns the host service as served to the plugin named pluginName,
// answering the capabilities issued to it.
func (s *XoloHostService) boundTo(pluginName string, caps *capabilities) *pluginBoundHostService {
	return &pluginBoundHostService{XoloHostService: s, pluginName: pluginName, capabilities: caps}
}

// errOutOfScope is the answer to any request outside the plugin's call.
var errOutOfScope = status.Error(codes.PermissionDenied, "a plugin can only reach its own data, for the call it is serving")

// authorize returns the grant of the call the plugin is serving, after
// checking that the request names the calling plugin and fits the grant.
func (s *pluginBoundHostService) authorize(ctx context.Context, method, requestedPlugin string, fits func(ScopeGrant) bool) (ScopeGrant, error) {
	grant, ok := s.capabilities.grantFromIncoming(ctx)
	switch {
	case !ok:
		s.refuse(ctx, method, "no valid capability: call the host with the context of the call being served", requestedPlugin)
	case requestedPlugin != s.pluginName:
		s.refuse(ctx, method, "named another plugin", requestedPlugin)
	case !fits(grant):
		s.refuse(ctx, method, "out of the scope of the call", requestedPlugin)
	default:
		return grant, nil
	}
	return ScopeGrant{}, errOutOfScope
}

func (s *pluginBoundHostService) refuse(ctx context.Context, method, reason, requestedPlugin string) {
	slog.WarnContext(ctx, "host service: plugin request refused",
		slog.String("method", method),
		slog.String("plugin", s.pluginName),
		slog.String("requested_plugin", requestedPlugin),
		slog.String("reason", reason),
	)
}

func (s *pluginBoundHostService) GetConfig(ctx context.Context, req *proto.GetConfigRequest) (*proto.GetConfigResponse, error) {
	if _, err := s.authorize(ctx, "GetConfig", req.GetPluginName(), func(g ScopeGrant) bool {
		return g.allowsConfigScope(req.GetOrgId())
	}); err != nil {
		return nil, err
	}
	return s.XoloHostService.GetConfig(ctx, req)
}

func (s *pluginBoundHostService) SaveConfig(ctx context.Context, req *proto.SaveConfigRequest) (*proto.SaveConfigResponse, error) {
	if _, err := s.authorize(ctx, "SaveConfig", req.GetPluginName(), func(g ScopeGrant) bool {
		return g.allowsConfigScope(req.GetOrgId())
	}); err != nil {
		return nil, err
	}
	return s.XoloHostService.SaveConfig(ctx, req)
}

// GetSecret reads a secret of the plugin. From the UI of the plugin and in the
// scope of the organization, it is held to the pipelines the member may edit,
// like the writes of SetSecret. Anywhere else the scope alone decides.
func (s *pluginBoundHostService) GetSecret(ctx context.Context, req *proto.GetSecretRequest) (*proto.GetSecretResponse, error) {
	grant, err := s.authorize(ctx, "GetSecret", req.GetPluginName(), func(g ScopeGrant) bool {
		return g.allowsSecretScope(req.GetScopeId())
	})
	if err != nil {
		return nil, err
	}
	if grant.administers(req.GetScopeId()) {
		if err := s.authorizeSecretReadAsAdministrator(ctx, grant, req.GetPluginName(), req.GetNodeId(), req.GetKey()); err != nil {
			return nil, err
		}
	}
	return s.XoloHostService.GetSecret(ctx, req)
}

// SetSecret writes a secret of the plugin. From the UI of the plugin and in
// the scope of the organization, it is the write of an administrator to the
// pipeline that places the node: it obeys the write authority of that
// pipeline and is audited (see AdministratorSecrets). Anywhere else it is
// runtime state of the plugin, written as is.
func (s *pluginBoundHostService) SetSecret(ctx context.Context, req *proto.SetSecretRequest) (*proto.SetSecretResponse, error) {
	grant, err := s.authorize(ctx, "SetSecret", req.GetPluginName(), func(g ScopeGrant) bool {
		return g.allowsSecretScope(req.GetScopeId())
	})
	if err != nil {
		return nil, err
	}
	if grant.administers(req.GetScopeId()) {
		value := req.GetValue()
		if err := s.writeSecretAsAdministrator(ctx, "set", grant, req.GetPluginName(), req.GetNodeId(), req.GetKey(), &value); err != nil {
			return nil, err
		}
		return &proto.SetSecretResponse{}, nil
	}
	return s.XoloHostService.SetSecret(ctx, req)
}

// DeleteSecret removes a secret of the plugin, under the rule of SetSecret.
func (s *pluginBoundHostService) DeleteSecret(ctx context.Context, req *proto.DeleteSecretRequest) (*proto.DeleteSecretResponse, error) {
	grant, err := s.authorize(ctx, "DeleteSecret", req.GetPluginName(), func(g ScopeGrant) bool {
		return g.allowsSecretScope(req.GetScopeId())
	})
	if err != nil {
		return nil, err
	}
	if grant.administers(req.GetScopeId()) {
		if err := s.writeSecretAsAdministrator(ctx, "delete", grant, req.GetPluginName(), req.GetNodeId(), req.GetKey(), nil); err != nil {
			return nil, err
		}
		return &proto.DeleteSecretResponse{}, nil
	}
	return s.XoloHostService.DeleteSecret(ctx, req)
}

// ListModels lists the models of the call's organization only, those the
// call's access lets the plugin call.
func (s *pluginBoundHostService) ListModels(ctx context.Context, req *proto.ListModelsForOrgRequest) (*proto.ListModelsForOrgResponse, error) {
	grant, err := s.authorize(ctx, "ListModels", s.pluginName, func(g ScopeGrant) bool {
		return g.allowsOrg(req.GetOrgId())
	})
	if err != nil {
		return nil, err
	}
	return s.XoloHostService.listModels(ctx, req, grant.Models)
}

// ChatCompletion calls a model of the call's organization, for the call's
// user: a request naming no user is attributed to the call's, so that a
// plugin cannot drop the attribution of what it spends. The model is held to
// the call's access: a plugin serving a personal virtual model reaches only
// what the request may use itself.
func (s *pluginBoundHostService) ChatCompletion(ctx context.Context, req *proto.HostChatCompletionRequest) (*proto.HostChatCompletionResponse, error) {
	grant, err := s.authorize(ctx, "ChatCompletion", s.pluginName, func(g ScopeGrant) bool {
		return g.allowsOrg(req.GetOrgId()) && g.allowsUser(req.GetUserId())
	})
	if err != nil {
		return nil, err
	}
	bound := protobuf.Clone(req).(*proto.HostChatCompletionRequest)
	if bound.UserId == "" {
		bound.UserId = grant.UserID
	}
	return s.XoloHostService.chatCompletion(ctx, bound, grant.Models)
}

// EmitEvent attributes the event to the calling plugin and to the call it
// serves. An event is not refused for naming another plugin: the name only
// sets its source and type prefix, which are forced instead, so a plugin
// never loses its events and never impersonates another one. Its organization
// and user must be those of the call; an event naming none gets the call's,
// so that it lands in the feed of the organization being served. An event is
// platform-wide only when the call has no organization (a personal UI).
func (s *pluginBoundHostService) EmitEvent(ctx context.Context, req *proto.EmitEventRequest) (*proto.EmitEventResponse, error) {
	grant, err := s.authorize(ctx, "EmitEvent", s.pluginName, func(g ScopeGrant) bool {
		return (req.GetOrgId() == "" || g.allowsOrg(req.GetOrgId())) && g.allowsUser(req.GetUserId())
	})
	if err != nil {
		return nil, err
	}
	bound := &proto.EmitEventRequest{}
	if req != nil {
		bound = protobuf.Clone(req).(*proto.EmitEventRequest)
	}
	bound.PluginName = s.pluginName
	if bound.OrgId == "" {
		bound.OrgId = grant.OrgID
	}
	if bound.UserId == "" {
		bound.UserId = grant.UserID
	}
	return s.XoloHostService.EmitEvent(ctx, bound)
}
